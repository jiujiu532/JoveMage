<template>
  <div class="cg-panel">
    <FormSection
      collapsible
      icon="mdi:chat-outline"
      title="ChatGPT"
      subtitle="主体渠道：模型与线路配置、探活、出图节奏与官网会话清理。账号策略未覆盖时跟随全局默认。"
    >
      <div class="cg-stack">
        <div class="cg-hero cg-hero--on">
          <div class="cg-hero__icon" aria-hidden="true">
            <Icon icon="mdi:chat-outline" class="h-5 w-5" />
          </div>
          <div class="cg-hero__text">
            <p class="cg-hero__title">ChatGPT 渠道</p>
            <p class="cg-hero__desc">
              默认主体渠道，始终可用。支持统一对外模型配置、Web / Codex 自动分流、探活、出图节奏与渠道账号策略。
            </p>
          </div>
          <div class="cg-hero__control">
            <span class="cg-hero__badge">主体 · 默认开</span>
          </div>
        </div>

        <!-- 模型与线路配置 -->
        <section class="cg-card">
          <header class="cg-card__header">
            <span class="cg-card__icon" aria-hidden="true"><Icon icon="mdi:tune-variant" class="h-4 w-4" /></span>
            <div class="cg-card__headtext">
              <p class="cg-card__title">模型与线路配置</p>
              <p class="cg-card__desc">统一对外生图模型名、Web / Codex 上游参数与单号每日生图软上限。</p>
            </div>
            <span class="cg-card__tag">model · route</span>
          </header>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <FormField label="对外生图模型名称">
              <template #label-extra>
                <HelpTip text="对外 /v1/models 与 /v1/images/* 提供的 ChatGPT 生图模型名，留空默认 gpt-image-2.6，以后出新模型可直接在此修改。" />
              </template>
              <Input
                v-model.trim="settings.image_model_name"
                block
                root-class="font-mono"
                placeholder="gpt-image-2.6"
              />
            </FormField>
            <FormField label="网页端上游模型">
              <template #label-extra>
                <HelpTip text="ChatGPT 网页线路发给上游的模型参数，默认 auto。" />
              </template>
              <Input
                v-model.trim="settings.default_upstream_model_name"
                block
                root-class="font-mono"
                placeholder="auto"
              />
            </FormField>
            <FormField label="Codex 编排模型">
              <template #label-extra>
                <HelpTip text="Codex 线路顶层编排模型，默认 gpt-6-luna。" />
              </template>
              <Input
                v-model.trim="settings.image_codex_model"
                block
                root-class="font-mono"
                placeholder="gpt-6-luna"
              />
            </FormField>
            <FormField label="Codex 画图模型">
              <template #label-extra>
                <HelpTip text="Codex 画图工具实际使用的模型，默认 gpt-image-2.6。" />
              </template>
              <Input
                v-model.trim="settings.image_codex_image_model"
                block
                root-class="font-mono"
                placeholder="gpt-image-2.6"
              />
            </FormField>
            <FormField label="单号每日生图软上限">
              <template #label-extra>
                <HelpTip text="按北京时间自然日统计，0 表示不限制，仅按上游限流动态冷却。" />
              </template>
              <Input
                :model-value="imageAccountDailyLimitField.input.value"
                type="number"
                step="1"
                min="0"
                block
                placeholder="0"
                @update:model-value="imageAccountDailyLimitField.update"
                @blur="imageAccountDailyLimitField.blur"
              />
            </FormField>
          </div>
          <p class="cg-card__hint">
            对外模型名留空时自动回落 <code class="font-mono text-foreground">gpt-image-2.6</code>；单号每日软上限按北京时间自然日统计，0 表示不限制。
          </p>
        </section>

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
                min="1"
                block
                placeholder="5"
                @update:model-value="probeIntervalField.update"
                @blur="probeIntervalField.blur"
              />
            </FormField>
          </div>
          <p class="cg-card__hint">
            全局默认（未单独设置时生效）：异常账号 {{ globalInvalidLabel }} · 额度耗尽 {{ globalExhaustedLabel }}
          </p>
        </section>

        <!-- 出图节奏：ChatGPT 轮询、SSE 流与 Codex 超时 -->
        <section class="cg-card">
          <header class="cg-card__header">
            <span class="cg-card__icon" aria-hidden="true"><Icon icon="mdi:timer-sand" class="h-4 w-4" /></span>
            <div class="cg-card__headtext">
              <p class="cg-card__title">出图节奏</p>
              <p class="cg-card__desc">ChatGPT 网页端轮询节奏、SSE 流超时、超时后额外等待与 Codex 生图超时。</p>
            </div>
            <span class="cg-card__tag">poll · stream · codex</span>
          </header>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <FormField label="轮询首轮等待（秒）">
              <template #label-extra>
                <HelpTip text="发起生图任务后首次轮询前等待的秒数，默认 10 秒。" />
              </template>
              <Input
                :model-value="imagePollInitialWaitField.input.value"
                type="number"
                step="1"
                min="0"
                block
                placeholder="10"
                @update:model-value="imagePollInitialWaitField.update"
                @blur="imagePollInitialWaitField.blur"
              />
            </FormField>
            <FormField label="轮询间隔（秒）">
              <template #label-extra>
                <HelpTip text="两次轮询任务状态之间的等待秒数，默认 5 秒（最小 1 秒，整数）。" />
              </template>
              <Input
                :model-value="imagePollIntervalField.input.value"
                type="number"
                step="1"
                min="1"
                block
                placeholder="5"
                @update:model-value="imagePollIntervalField.update"
                @blur="imagePollIntervalField.blur"
              />
            </FormField>
            <FormField label="图片轮询超时（秒）">
              <template #label-extra>
                <HelpTip text="单位秒，等待上游图片结果的最长时间，默认 300 秒。" />
              </template>
              <Input
                :model-value="imagePollTimeoutField.input.value"
                type="number"
                step="1"
                min="1"
                block
                placeholder="300"
                @update:model-value="imagePollTimeoutField.update"
                @blur="imagePollTimeoutField.blur"
              />
            </FormField>
            <FormField label="Codex 生图超时（秒）">
              <template #label-extra>
                <HelpTip text="单位秒，Codex 线路单次生图最长时间，范围 30–3600 秒，默认 1200 秒。" />
              </template>
              <Input
                :model-value="imageCodexTimeoutField.input.value"
                type="number"
                step="1"
                min="30"
                max="3600"
                block
                placeholder="1200"
                @update:model-value="imageCodexTimeoutField.update"
                @blur="imageCodexTimeoutField.blur"
              />
            </FormField>
            <FormField label="上游流超时（秒）">
              <template #label-extra>
                <HelpTip text="单位秒，限制 ChatGPT 生图 SSE 流最长等待时间，默认 300 秒。" />
              </template>
              <Input
                :model-value="imageStreamTimeoutField.input.value"
                type="number"
                step="1"
                min="1"
                block
                placeholder="300"
                @update:model-value="imageStreamTimeoutField.update"
                @blur="imageStreamTimeoutField.blur"
              />
            </FormField>
            <FormField label="超时继续等待（秒）">
              <template #label-extra>
                <HelpTip text="单位秒，图片超时后继续等待的额外时间，默认 30 秒。" />
              </template>
              <Input
                :model-value="imageTimeoutRetryField.input.value"
                type="number"
                step="1"
                min="1"
                block
                placeholder="30"
                @update:model-value="imageTimeoutRetryField.update"
                @blur="imageTimeoutRetryField.blur"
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
                step="0.5"
                min="0.5"
                block
                placeholder="5"
                :disabled="!settings.image_settle_enabled"
                @update:model-value="imageSettleSecondsField.update"
                @blur="imageSettleSecondsField.blur"
              />
            </FormField>
          </div>
        </section>

        <SurfaceBox tone="muted" density="compact" class="text-xs leading-5 text-muted-foreground">
          出站代理与基础运维参数仍在「基础配置」公共区。本页模型配置、超时与会话清理只影响 ChatGPT 出图链路。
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
import { useToast } from '@/composables/useToast'
import type { ChannelSettingsEntry, Settings } from '@/types/api'

const props = defineProps<{
  settings: Settings
}>()

const toast = useToast()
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
  blur: () => void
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
  options: { integer?: boolean; min?: number; max?: number; fallback?: number; label?: string } = {},
): NumberFieldBinding {
  const input = ref('')

  watch(getter, (value) => {
    const next = String(value)
    if (input.value !== next) input.value = next
  }, { immediate: true })

  const commit = (raw: string) => {
    const min = options.min ?? 0
    const current = getter()
    // 空串或 NaN 优先回弹当前有效值，避免静默覆盖用户已保存的自定义配置
    const fallback = Number.isFinite(current) ? current : (options.fallback ?? min)
    const trimmed = raw.trim()
    const parsed = trimmed === '' ? Number.NaN : Number(trimmed)
    const next = !Number.isFinite(parsed)
      ? fallback
      : (options.integer
        ? intValue(parsed, fallback, min, options.max)
        : numberValue(parsed, fallback, min, options.max))
    // 仅在规范化后的值确实发生变化时写入，杜绝无修改失焦触发误脏状态
    if (next !== current) {
      setter(next)
    }
    input.value = String(next)
    if (Number.isFinite(parsed) && parsed !== next) {
      const label = options.label ? `「${options.label}」` : '当前配置项'
      const rangeText = typeof options.max === 'number' ? `${min}–${options.max}` : `≥ ${min}`
      if (parsed < min || (typeof options.max === 'number' && parsed > options.max)) {
        toast.info(`${label}超出允许范围（${rangeText}），已自动调整为 ${next}`)
      } else {
        toast.info(`${label}已按允许范围自动调整为 ${next}`)
      }
    }
  }

  const update = (value: string) => {
    input.value = value
    const trimmed = value.trim()
    if (trimmed === '') return
    const parsed = Number(trimmed)
    if (!Number.isFinite(parsed)) return
    const min = options.min ?? 0
    if (parsed < min) return
    if (typeof options.max === 'number' && parsed > options.max) return
    if (options.integer && !Number.isInteger(parsed)) return
    const current = getter()
    const fallback = Number.isFinite(current) ? current : (options.fallback ?? min)
    const next = options.integer
      ? intValue(parsed, fallback, min, options.max)
      : numberValue(parsed, fallback, min, options.max)
    if (next !== current) {
      setter(next)
    }
  }

  const blur = () => {
    commit(input.value)
  }

  return { input, update, blur }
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
  { integer: true, min: 1, fallback: 5, label: '探活间隔' },
)

const imageAccountDailyLimitField = createNumberField(
  () => Number(props.settings.image_account_daily_limit ?? 0),
  (value) => {
    props.settings.image_account_daily_limit = value
  },
  { integer: true, min: 0, fallback: 0, label: '单号每日生图软上限' },
)

const imagePollInitialWaitField = createNumberField(
  () => Number(props.settings.image_poll_initial_wait_secs ?? 10),
  (value) => {
    props.settings.image_poll_initial_wait_secs = value
  },
  { integer: true, min: 0, fallback: 10, label: '轮询首轮等待（秒）' },
)

const imagePollIntervalField = createNumberField(
  () => Number(props.settings.image_poll_interval_secs ?? 5),
  (value) => {
    props.settings.image_poll_interval_secs = value
  },
  { integer: true, min: 1, fallback: 5, label: '轮询间隔（秒）' },
)

const imagePollTimeoutField = createNumberField(
  () => Number(props.settings.image_poll_timeout_secs ?? 300),
  (value) => {
    props.settings.image_poll_timeout_secs = value
  },
  { integer: true, min: 1, fallback: 300, label: '图片轮询超时（秒）' },
)

const imageCodexTimeoutField = createNumberField(
  () => Number(props.settings.image_codex_timeout_secs ?? 1200),
  (value) => {
    props.settings.image_codex_timeout_secs = value
  },
  { integer: true, min: 30, max: 3600, fallback: 1200, label: 'Codex 生图超时（秒）' },
)

const imageStreamTimeoutField = createNumberField(
  () => Number(props.settings.image_stream_timeout_secs ?? 300),
  (value) => {
    props.settings.image_stream_timeout_secs = value
  },
  { integer: true, min: 1, fallback: 300, label: '上游流超时（秒）' },
)

const imageTimeoutRetryField = createNumberField(
  () => Number(props.settings.image_timeout_retry_secs ?? 30),
  (value) => {
    props.settings.image_timeout_retry_secs = value
  },
  { integer: true, min: 1, fallback: 30, label: '超时继续等待（秒）' },
)

const imageSettleSecondsField = createNumberField(
  () => Number(props.settings.image_settle_secs ?? 5),
  (value) => {
    props.settings.image_settle_secs = value
  },
  { min: 0.5, fallback: 5, label: '二次确认等待（秒）' },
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

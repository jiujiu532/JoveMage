<template>
  <div class="ig-panel">
    <FormSection
      collapsible
      icon="mdi:creation-outline"
      title="igly"
      subtitle="igly 独立图像渠道（Cookie / Session 凭据，Credits 积分计量）。账号 source_type=igly，模型前缀 igly-*。"
    >
      <div class="ig-stack">
        <div class="ig-hero" :class="{ 'ig-hero--on': channelEnabled }">
          <div class="ig-hero__icon" aria-hidden="true">
            <Icon icon="mdi:creation-outline" class="h-5 w-5" />
          </div>
          <div class="ig-hero__text">
            <p class="ig-hero__title">igly 渠道</p>
            <p class="ig-hero__desc">
              {{
                channelEnabled
                  ? '已启用：调度 igly 账号池并对外暴露 igly-* 文生图模型。'
                  : '已停用：不调度 igly 账号，也不在 /v1/models 中暴露 igly-* 模型。'
              }}
            </p>
          </div>
          <div class="ig-hero__control">
            <Checkbox
              :model-value="channelEnabled"
              @update:model-value="setChannelEnabled(Boolean($event))"
            >
              {{ channelEnabled ? '已启用' : '启用' }}
            </Checkbox>
          </div>
        </div>

        <section class="ig-card">
          <header class="ig-card__header">
            <span class="ig-card__icon" aria-hidden="true"><Icon icon="mdi:image-outline" class="h-4 w-4" /></span>
            <div class="ig-card__headtext">
              <p class="ig-card__title">图像生成配置</p>
              <p class="ig-card__desc">文生图（igly-nano-banana-2 / igly-nano-banana-pro）超时、轮询间隔与默认模型。不支持参考图编辑（edit）。</p>
            </div>
            <span class="ig-card__tag">image · credits</span>
          </header>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <FormField label="生成超时">
              <template #label-extra>
                <HelpTip text="单位秒，单次 igly 生图从提交到返回结果的最长等待时间。" />
              </template>
              <Input
                :model-value="genTimeoutField.input.value"
                type="number"
                step="1"
                block
                placeholder="180"
                @update:model-value="genTimeoutField.update"
              />
            </FormField>

            <FormField label="轮询间隔">
              <template #label-extra>
                <HelpTip text="单位秒，查询上游任务状态的间隔时间，默认 2 秒。" />
              </template>
              <Input
                :model-value="pollIntervalField.input.value"
                type="number"
                step="1"
                block
                placeholder="2"
                @update:model-value="pollIntervalField.update"
              />
            </FormField>

            <FormField label="最大重试次数">
              <template #label-extra>
                <HelpTip text="遇到可轮换错误（单号积分不足或会话失效）时的最大换号重试次数。" />
              </template>
              <Input
                :model-value="retryMaxField.input.value"
                type="number"
                step="1"
                block
                placeholder="3"
                @update:model-value="retryMaxField.update"
              />
            </FormField>

            <FormField label="默认模型">
              <template #label-extra>
                <HelpTip text="igly 渠道默认模型 ID，例如 igly-nano-banana-2。" />
              </template>
              <Input
                v-model.trim="defaultModelProxy"
                block
                root-class="font-mono"
                placeholder="igly-nano-banana-2"
                list="igly-default-model-suggestions"
              />
              <datalist id="igly-default-model-suggestions">
                <option v-for="model in defaultModelSuggestions" :key="model" :value="model" />
              </datalist>
            </FormField>

            <FormField label="站点 Base URL" class="sm:col-span-2">
              <template #label-extra>
                <HelpTip text="igly 上游服务根地址，默认 https://igly.ai。" />
              </template>
              <Input
                v-model.trim="baseUrlProxy"
                block
                root-class="font-mono"
                placeholder="https://igly.ai"
              />
            </FormField>

            <FormField label="余额有效期" class="sm:col-span-2">
              <template #label-extra>
                <HelpTip text="单位分钟。积分缓存超过该时长后视为待确认，调度或探活时将刷新余额。" />
              </template>
              <Input
                :model-value="creditsTtlField.input.value"
                type="number"
                step="1"
                block
                placeholder="30"
                @update:model-value="creditsTtlField.update"
              />
            </FormField>
          </div>
        </section>

        <section class="ig-card">
          <header class="ig-card__header">
            <span class="ig-card__icon" aria-hidden="true"><Icon icon="mdi:account-cog-outline" class="h-4 w-4" /></span>
            <div class="ig-card__headtext">
              <p class="ig-card__title">账号策略</p>
              <p class="ig-card__desc">写入 channels.igly.*；选择「跟随全局」时继承基础配置中的全局账号策略。</p>
            </div>
            <span class="ig-card__tag">override · probe</span>
          </header>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <FormField label="自动移除异常账号">
              <template #label-extra>
                <HelpTip text="三态：跟随全局 / 开启 / 关闭。写入 channels.igly.auto_remove_invalid。" />
              </template>
              <GroupedSelectMenu
                :model-value="invalidPolicy"
                :options="triStateOptions"
                selected-indicator="none"
                aria-label="igly 自动移除异常账号"
                block
                @update:model-value="setInvalidPolicy"
              />
            </FormField>
            <FormField label="自动移除额度耗尽账号">
              <template #label-extra>
                <HelpTip text="三态：跟随全局 / 开启 / 关闭。写入 channels.igly.auto_remove_exhausted。" />
              </template>
              <GroupedSelectMenu
                :model-value="exhaustedPolicy"
                :options="triStateOptions"
                selected-indicator="none"
                aria-label="igly 自动移除额度耗尽账号"
                block
                @update:model-value="setExhaustedPolicy"
              />
            </FormField>
            <FormField label="探活间隔">
              <template #label-extra>
                <HelpTip text="单位分钟。写入 channels.igly.probe_interval_minutes。" />
              </template>
              <Input
                :model-value="probeIntervalField.input.value"
                type="number"
                step="1"
                block
                placeholder="30"
                @update:model-value="probeIntervalField.update"
              />
            </FormField>
          </div>
          <p class="ig-card__hint">
            全局默认（未单独覆盖时生效）：异常账号 {{ globalInvalidLabel }} · 额度耗尽 {{ globalExhaustedLabel }}
          </p>
        </section>

        <SurfaceBox tone="muted" density="compact" class="text-xs leading-5 text-muted-foreground">
          请在「账号管理」中选择渠道 igly，以 <code class="font-mono text-foreground">source_type = igly</code> 批量导入或手动录入 Session Token / Cookie。本渠道与 ChatGPT、Vivify 独立建池与探活。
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
import { FALLBACK_IGLY_IMAGE_MODELS } from '@/config/modelCatalog'
import type { ChannelSettingsEntry, Settings } from '@/types/api'

const props = defineProps<{
  settings: Settings
}>()

const CHANNEL_ID = 'igly'

const triStateOptions = [
  { label: '跟随全局', value: 'follow' },
  { label: '开启', value: 'on' },
  { label: '关闭', value: 'off' },
]

const defaultModelSuggestions = [...FALLBACK_IGLY_IMAGE_MODELS]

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

function createNumberField(
  getter: () => number,
  setter: (value: number) => void,
  options: { min?: number; max?: number; fallback?: number } = {},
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
    setter(intValue(parsed, fallback, min, options.max))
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

const channelEnabled = computed(() => Boolean(props.settings.channels?.[CHANNEL_ID]?.enabled))

function setChannelEnabled(enabled: boolean) {
  ensureChannelEntry().enabled = enabled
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

const genTimeoutField = createNumberField(
  () => Number(props.settings.channels?.[CHANNEL_ID]?.gen_timeout_sec ?? 180),
  (value) => {
    ensureChannelEntry().gen_timeout_sec = value
  },
  { min: 1, fallback: 180 },
)

const pollIntervalField = createNumberField(
  () => Number(props.settings.channels?.[CHANNEL_ID]?.poll_interval_sec ?? 2),
  (value) => {
    ensureChannelEntry().poll_interval_sec = value
  },
  { min: 1, fallback: 2 },
)

const retryMaxField = createNumberField(
  () => Number(props.settings.channels?.[CHANNEL_ID]?.retry_max_attempts ?? 3),
  (value) => {
    ensureChannelEntry().retry_max_attempts = value
  },
  { min: 1, fallback: 3 },
)

const defaultModelProxy = computed({
  get: () => String(props.settings.channels?.[CHANNEL_ID]?.default_model || 'igly-nano-banana-2'),
  set: (value: string) => {
    ensureChannelEntry().default_model = value.trim()
  },
})

const baseUrlProxy = computed({
  get: () => String(props.settings.channels?.[CHANNEL_ID]?.base_url || 'https://igly.ai'),
  set: (value: string) => {
    ensureChannelEntry().base_url = value.trim().replace(/\/+$/, '')
  },
})

const creditsTtlField = createNumberField(
  () => Number(props.settings.channels?.[CHANNEL_ID]?.credits_ttl_minutes ?? 30),
  (value) => {
    ensureChannelEntry().credits_ttl_minutes = value
  },
  { min: 1, fallback: 30 },
)

const probeIntervalField = createNumberField(
  () => Number(props.settings.channels?.[CHANNEL_ID]?.probe_interval_minutes ?? 30),
  (value) => {
    ensureChannelEntry().probe_interval_minutes = value
  },
  { min: 1, fallback: 30 },
)
</script>

<style scoped>
.ig-panel {
  width: 100%;
  max-width: none;
}

.ig-stack {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.ig-hero {
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 14px 16px;
  border: 2px solid var(--bauhaus-line-soft);
  border-radius: var(--radius);
  background: hsl(var(--card));
  transition: border-color 0.15s ease, box-shadow 0.15s ease, background 0.15s ease;
}
.ig-hero--on {
  border-color: var(--bauhaus-ink);
  box-shadow: var(--shadow-hard-sm);
}
.ig-hero__icon {
  display: grid;
  place-items: center;
  width: 40px;
  height: 40px;
  flex-shrink: 0;
  border: 2px solid var(--bauhaus-ink);
  border-radius: var(--radius);
  background: hsl(var(--muted));
  color: hsl(var(--muted-foreground));
  transition: background 0.15s ease, color 0.15s ease;
}
.ig-hero--on .ig-hero__icon {
  background: #0e8a9e;
  color: #fff;
  border-color: var(--bauhaus-ink);
}
.ig-hero__text {
  min-width: 0;
  flex: 1;
}
.ig-hero__title {
  margin: 0;
  font-size: 14px;
  font-weight: 700;
  color: hsl(var(--foreground));
}
.ig-hero__desc {
  margin: 2px 0 0;
  font-size: 12px;
  line-height: 1.5;
  color: hsl(var(--muted-foreground));
}
.ig-hero__control {
  flex-shrink: 0;
}

.ig-card {
  padding: 14px 16px;
  border: 2px solid var(--bauhaus-ink);
  border-radius: var(--radius);
  background: hsl(var(--card));
  box-shadow: var(--shadow-hard-sm);
}
.ig-card__header {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-bottom: 12px;
  padding-bottom: 10px;
  border-bottom: 1px solid var(--bauhaus-line-soft);
}
.ig-card__icon {
  display: grid;
  place-items: center;
  width: 28px;
  height: 28px;
  flex-shrink: 0;
  border: 2px solid var(--bauhaus-ink);
  border-radius: var(--radius);
  background: color-mix(in srgb, #0e8a9e 16%, hsl(var(--card)));
  color: #0e8a9e;
}
.ig-card__headtext {
  min-width: 0;
  flex: 1;
}
.ig-card__title {
  margin: 0;
  font-size: 13px;
  font-weight: 700;
  color: hsl(var(--foreground));
}
.ig-card__desc {
  margin: 1px 0 0;
  font-size: 12px;
  line-height: 1.45;
  color: hsl(var(--muted-foreground));
}
.ig-card__tag {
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
.ig-card__hint {
  margin: 10px 0 0;
  font-size: 11px;
  line-height: 1.45;
  color: hsl(var(--muted-foreground));
}

html[data-theme='dark'] .ig-card,
html[data-theme='dark'] .ig-hero {
  background: var(--bauhaus-card);
}
html[data-theme='dark'] .ig-hero--on,
html[data-theme='dark'] .ig-card {
  box-shadow: var(--shadow-hard-soft);
}
</style>

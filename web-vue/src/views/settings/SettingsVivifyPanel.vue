<template>
  <div class="vv-panel">
    <FormSection
      collapsible
      icon="mdi:image-auto-adjust"
      title="Vivify"
      subtitle="vivify.video 旁路图像渠道（kie 封装）。账号 source_type=vivify，模型前缀 vivify-*。"
    >
      <div class="vv-stack">
        <div class="vv-hero" :class="{ 'vv-hero--on': settings.vivify_enabled }">
          <div class="vv-hero__icon" aria-hidden="true">
            <Icon icon="mdi:image-auto-adjust" class="h-5 w-5" />
          </div>
          <div class="vv-hero__text">
            <p class="vv-hero__title">Vivify 渠道</p>
            <p class="vv-hero__desc">
              {{
                settings.vivify_enabled
                  ? '已启用：调度 vivify 账号并对外放出 vivify-* 模型。'
                  : '已停用：不调度 vivify 账号，也不对外放出 vivify 模型。'
              }}
            </p>
          </div>
          <div class="vv-hero__control">
            <Checkbox
              :model-value="Boolean(settings.vivify_enabled)"
              @update:model-value="settings.vivify_enabled = Boolean($event)"
            >
              {{ settings.vivify_enabled ? '已启用' : '启用' }}
            </Checkbox>
          </div>
        </div>

        <section class="vv-card">
          <header class="vv-card__header">
            <span class="vv-card__icon" aria-hidden="true"><Icon icon="mdi:image-outline" class="h-4 w-4" /></span>
            <div class="vv-card__headtext">
              <p class="vv-card__title">图像生成</p>
              <p class="vv-card__desc">文生图（gpt-image-2）的等待节奏与默认模型。积分：1K=6 / 2K=10 / 4K=16；新号约 12 分。</p>
            </div>
            <span class="vv-card__tag">text2image · credits</span>
          </header>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <FormField label="生成超时">
              <template #label-extra>
                <HelpTip text="单位秒，单次 vivify 生图从提交到拿到结果的最长等待。" />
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
                <HelpTip text="单位秒，轮询 /api/ai/query 的间隔，默认 2 秒。" />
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
                <HelpTip text="可轮换错误（额度/会话失效等）时的最大换号重试次数。" />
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
                <HelpTip text="Vivify 渠道默认模型 id，例如 vivify-gpt-image-2。" />
              </template>
              <Input
                v-model.trim="defaultModelProxy"
                block
                root-class="font-mono"
                placeholder="vivify-gpt-image-2"
                list="vivify-default-model-suggestions"
              />
              <datalist id="vivify-default-model-suggestions">
                <option v-for="model in defaultModelSuggestions" :key="model" :value="model" />
              </datalist>
            </FormField>

            <FormField label="站点 Base URL" class="sm:col-span-2">
              <template #label-extra>
                <HelpTip text="vivify 上游根地址，默认 https://vivify.video。一般无需修改。" />
              </template>
              <Input
                v-model.trim="baseUrlProxy"
                block
                root-class="font-mono"
                placeholder="https://vivify.video"
              />
            </FormField>

            <FormField label="余额有效期" class="sm:col-span-2">
              <template #label-extra>
                <HelpTip text="单位分钟。余额查询结果超过该时长视为待确认，选中该号时会顺手刷新一次余额；余额不足最便宜档的账号不会参与生图轮询。" />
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

        <section class="vv-card">
          <header class="vv-card__header">
            <span class="vv-card__icon" aria-hidden="true"><Icon icon="mdi:account-cog-outline" class="h-4 w-4" /></span>
            <div class="vv-card__headtext">
              <p class="vv-card__title">账号策略</p>
              <p class="vv-card__desc">未设置则用全局默认。余额低于最便宜档（1K=6 分）会标「限流」；开启下方「额度耗尽」后才会自动删除。</p>
            </div>
            <span class="vv-card__tag">override · probe</span>
          </header>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <FormField label="自动移除异常账号">
              <template #label-extra>
                <HelpTip text="三态：跟随全局 / 开启 / 关闭。写入 channels.vivify.auto_remove_invalid。" />
              </template>
              <GroupedSelectMenu
                :model-value="invalidPolicy"
                :options="triStateOptions"
                selected-indicator="none"
                aria-label="Vivify 自动移除异常账号"
                block
                @update:model-value="setInvalidPolicy"
              />
            </FormField>
            <FormField label="自动移除额度耗尽账号">
              <template #label-extra>
                <HelpTip text="探活余额 &lt; 最便宜档（1K=6）会先标限流。本项开启后才会删除这类废号；跟随全局时按全局「自动移除额度耗尽」开关。" />
              </template>
              <GroupedSelectMenu
                :model-value="exhaustedPolicy"
                :options="triStateOptions"
                selected-indicator="none"
                aria-label="Vivify 自动移除额度耗尽账号"
                block
                @update:model-value="setExhaustedPolicy"
              />
            </FormField>
            <FormField label="探活间隔">
              <template #label-extra>
                <HelpTip text="单位分钟。写入 channels.vivify.probe_interval_minutes，控制 vivify 账号探活频率。" />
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
          <p class="vv-card__hint">
            全局默认（未单独设置时生效）：异常账号 {{ globalInvalidLabel }} · 额度耗尽 {{ globalExhaustedLabel }}
          </p>
        </section>

        <SurfaceBox tone="muted" density="compact" class="text-xs leading-5 text-muted-foreground">
          账号请在「注册机」选择渠道 Vivify，或在「账号管理」以 source_type = vivify 录入（session_token 作 access_token，密码需保留以便续期）。
          本渠道与 ChatGPT / Firefly 的代理与 CF 清障链路相互独立。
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

const CHANNEL_ID = 'vivify'

/** 三态：follow=null 跟随全局；on/off 写入 channels.vivify */
const triStateOptions = [
  { label: '跟随全局', value: 'follow' },
  { label: '开启', value: 'on' },
  { label: '关闭', value: 'off' },
]

const defaultModelSuggestions = ['vivify-gpt-image-2']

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
  () => Number(props.settings.vivify_gen_timeout_sec ?? 180),
  (value) => {
    props.settings.vivify_gen_timeout_sec = value
  },
  { min: 1, fallback: 180 },
)

const pollIntervalField = createNumberField(
  () => Number(props.settings.vivify_poll_interval_sec ?? 2),
  (value) => {
    props.settings.vivify_poll_interval_sec = value
  },
  { min: 1, fallback: 2 },
)

const retryMaxField = createNumberField(
  () => Number(props.settings.vivify_retry_max_attempts ?? 3),
  (value) => {
    props.settings.vivify_retry_max_attempts = value
  },
  { min: 1, fallback: 3 },
)

const defaultModelProxy = computed({
  get: () => String(props.settings.vivify_default_model || ''),
  set: (value: string) => {
    props.settings.vivify_default_model = value.trim()
  },
})

const baseUrlProxy = computed({
  get: () => String(props.settings.vivify_base_url || ''),
  set: (value: string) => {
    props.settings.vivify_base_url = value.trim().replace(/\/+$/, '')
  },
})

const creditsTtlField = createNumberField(
  () => Number(props.settings.vivify_credits_ttl_minutes ?? 30),
  (value) => {
    props.settings.vivify_credits_ttl_minutes = value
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
.vv-panel {
  width: 100%;
  max-width: none;
}

.vv-stack {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

/* 渠道总开关：对齐 Firefly Bauhaus 墨线卡片 */
.vv-hero {
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 14px 16px;
  border: 2px solid var(--bauhaus-line-soft);
  border-radius: var(--radius);
  background: hsl(var(--card));
  transition: border-color 0.15s ease, box-shadow 0.15s ease, background 0.15s ease;
}
.vv-hero--on {
  border-color: var(--bauhaus-ink);
  box-shadow: var(--shadow-hard-sm);
}
.vv-hero__icon {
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
.vv-hero--on .vv-hero__icon {
  background: #7c3aed;
  color: #fff;
  border-color: var(--bauhaus-ink);
}
.vv-hero__text {
  min-width: 0;
  flex: 1;
}
.vv-hero__title {
  margin: 0;
  font-size: 14px;
  font-weight: 700;
  color: hsl(var(--foreground));
}
.vv-hero__desc {
  margin: 2px 0 0;
  font-size: 12px;
  line-height: 1.5;
  color: hsl(var(--muted-foreground));
}
.vv-hero__control {
  flex-shrink: 0;
}

/* 分区卡片 */
.vv-card {
  padding: 14px 16px;
  border: 2px solid var(--bauhaus-ink);
  border-radius: var(--radius);
  background: hsl(var(--card));
  box-shadow: var(--shadow-hard-sm);
}
.vv-card__header {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-bottom: 12px;
  padding-bottom: 10px;
  border-bottom: 1px solid var(--bauhaus-line-soft);
}
.vv-card__icon {
  display: grid;
  place-items: center;
  width: 28px;
  height: 28px;
  flex-shrink: 0;
  border: 2px solid var(--bauhaus-ink);
  border-radius: var(--radius);
  background: color-mix(in srgb, #8b5cf6 16%, hsl(var(--card)));
  color: #7c3aed;
}
.vv-card__headtext {
  min-width: 0;
  flex: 1;
}
.vv-card__title {
  margin: 0;
  font-size: 13px;
  font-weight: 700;
  color: hsl(var(--foreground));
}
.vv-card__desc {
  margin: 1px 0 0;
  font-size: 12px;
  line-height: 1.45;
  color: hsl(var(--muted-foreground));
}
.vv-card__tag {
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
.vv-card__hint {
  margin: 10px 0 0;
  font-size: 11px;
  line-height: 1.45;
  color: hsl(var(--muted-foreground));
}

html[data-theme='dark'] .vv-card,
html[data-theme='dark'] .vv-hero {
  background: var(--bauhaus-card);
}
html[data-theme='dark'] .vv-hero--on,
html[data-theme='dark'] .vv-card {
  box-shadow: var(--shadow-hard-soft);
}
</style>

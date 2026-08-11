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
import type { Settings } from '@/types/api'

const props = defineProps<{
  settings: Settings
}>()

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
</script>

<style scoped>
.vv-panel {
  min-width: 0;
}

.vv-stack {
  display: flex;
  flex-direction: column;
  gap: 1rem;
}

.vv-hero {
  display: flex;
  align-items: center;
  gap: 0.85rem;
  padding: 0.95rem 1rem;
  border-radius: 0.9rem;
  border: 1px solid color-mix(in srgb, var(--border) 88%, transparent);
  background: color-mix(in srgb, var(--card) 92%, transparent);
  transition: border-color 0.15s ease, background 0.15s ease;
}

.vv-hero--on {
  border-color: color-mix(in srgb, #8b5cf6 42%, var(--border));
  background: color-mix(in srgb, #8b5cf6 8%, var(--card));
}

.vv-hero__icon {
  display: grid;
  place-items: center;
  width: 2.4rem;
  height: 2.4rem;
  border-radius: 0.75rem;
  color: #7c3aed;
  background: color-mix(in srgb, #8b5cf6 14%, transparent);
  flex-shrink: 0;
}

.vv-hero__text {
  min-width: 0;
  flex: 1;
}

.vv-hero__title {
  margin: 0;
  font-size: 0.92rem;
  font-weight: 650;
  color: var(--foreground);
}

.vv-hero__desc {
  margin: 0.15rem 0 0;
  font-size: 0.78rem;
  line-height: 1.45;
  color: var(--muted-foreground);
}

.vv-hero__control {
  flex-shrink: 0;
}

.vv-card {
  border: 1px solid color-mix(in srgb, var(--border) 88%, transparent);
  border-radius: 0.9rem;
  padding: 0.95rem 1rem 1rem;
  background: color-mix(in srgb, var(--card) 96%, transparent);
}

.vv-card__header {
  display: flex;
  align-items: flex-start;
  gap: 0.7rem;
  margin-bottom: 0.85rem;
}

.vv-card__icon {
  display: grid;
  place-items: center;
  width: 1.85rem;
  height: 1.85rem;
  border-radius: 0.55rem;
  color: #7c3aed;
  background: color-mix(in srgb, #8b5cf6 12%, transparent);
  flex-shrink: 0;
}

.vv-card__headtext {
  min-width: 0;
  flex: 1;
}

.vv-card__title {
  margin: 0;
  font-size: 0.88rem;
  font-weight: 650;
}

.vv-card__desc {
  margin: 0.12rem 0 0;
  font-size: 0.75rem;
  line-height: 1.45;
  color: var(--muted-foreground);
}

.vv-card__tag {
  flex-shrink: 0;
  margin-top: 0.15rem;
  padding: 0.12rem 0.45rem;
  border-radius: 999px;
  font-size: 0.68rem;
  letter-spacing: 0.02em;
  color: #6d28d9;
  background: color-mix(in srgb, #8b5cf6 12%, transparent);
  border: 1px solid color-mix(in srgb, #8b5cf6 22%, transparent);
}
</style>

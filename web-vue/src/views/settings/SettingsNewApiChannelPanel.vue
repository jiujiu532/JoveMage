<template>
  <div class="nap-panel">
    <FormSection
      collapsible
      :icon="meta.icon"
      :title="meta.name"
      :subtitle="`${meta.name} 旁路图像渠道（new-api / token 凭证 / credits 计量）。账号 source_type=${channelId}，模型前缀 ${channelId}-*。`"
    >
      <div class="nap-stack">
        <!-- 渠道总开关：醒目大卡 -->
        <div class="nap-hero" :class="{ 'nap-hero--on': Boolean(entry?.enabled) }">
          <div class="nap-hero__icon" aria-hidden="true">
            <Icon :icon="meta.icon" class="h-5 w-5" />
          </div>
          <div class="nap-hero__text">
            <p class="nap-hero__title">{{ meta.name }} 渠道</p>
            <p class="nap-hero__desc">
              {{
                Boolean(entry?.enabled)
                  ? '已启用：调度该渠道账号并对外放出对应模型。'
                  : '已停用：不调度该渠道账号，也不对外放出模型。'
              }}
            </p>
          </div>
          <div class="nap-hero__control">
            <Checkbox
              :model-value="Boolean(entry?.enabled)"
              @update:model-value="setEnabled(Boolean($event))"
            >
              {{ Boolean(entry?.enabled) ? '已启用' : '启用' }}
            </Checkbox>
          </div>
        </div>

        <!-- 图像生成 -->
        <section class="nap-card">
          <header class="nap-card__header">
            <span class="nap-card__icon" aria-hidden="true"><Icon icon="mdi:image-outline" class="h-4 w-4" /></span>
            <div class="nap-card__headtext">
              <p class="nap-card__title">图像生成</p>
              <p class="nap-card__desc">文生图 / 图生图（gpt-image-2）的地址、模型与等待节奏。</p>
            </div>
            <span class="nap-card__tag">text2image · image2image</span>
          </header>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <FormField label="控制面 Base URL">
              <template #label-extra>
                <HelpTip text="注册 / 余额查询使用的控制面根地址（认证层契约键 control_base），例如 https://elss.ai/api。" />
              </template>
              <Input
                v-model.trim="controlBaseProxy"
                block
                root-class="font-mono"
                :placeholder="meta.controlBase"
              />
            </FormField>

            <FormField label="推理面 API Base URL">
              <template #label-extra>
                <HelpTip text="生图请求使用的推理面根地址（认证层契约键 api_base），例如 https://api.elss.ai。留空则用上游默认。" />
              </template>
              <Input
                v-model.trim="apiBaseProxy"
                block
                root-class="font-mono"
                :placeholder="meta.apiBase"
              />
            </FormField>

            <FormField label="默认模型">
              <template #label-extra>
                <HelpTip text="对外放出的默认模型 id，例如 elss-gpt-image-2。" />
              </template>
              <Input
                v-model.trim="defaultModelProxy"
                block
                root-class="font-mono"
                :placeholder="meta.defaultModel"
                list="nap-default-model-suggestions"
              />
              <datalist id="nap-default-model-suggestions">
                <option v-for="model in defaultModelSuggestions" :key="model" :value="model" />
              </datalist>
            </FormField>

            <FormField label="上游模型">
              <template #label-extra>
                <HelpTip text="发往 new-api 上游的真实模型 id，例如 gpt-image-2。" />
              </template>
              <Input
                v-model.trim="upstreamModelProxy"
                block
                root-class="font-mono"
                :placeholder="meta.upstreamModel"
              />
            </FormField>

            <FormField label="生成超时">
              <template #label-extra>
                <HelpTip text="单位秒，单次生图从提交到拿到结果的最长等待。" />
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

        <!-- 价格 / 配额 -->
        <section class="nap-card">
          <header class="nap-card__header">
            <span class="nap-card__icon" aria-hidden="true"><Icon icon="mdi:scale-balance" class="h-4 w-4" /></span>
            <div class="nap-card__headtext">
              <p class="nap-card__title">价格与配额</p>
              <p class="nap-card__desc">USD/张 价格表与 new-api quota → USD 换算除数。</p>
            </div>
            <span class="nap-card__tag">usd · quota</span>
          </header>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <FormField label="Quota 除数">
              <template #label-extra>
                <HelpTip text="new-api 内部 quota 转 USD：usd = quota / divisor。默认 500000。" />
              </template>
              <Input
                :model-value="quotaDivisorField.input.value"
                type="number"
                step="1"
                block
                placeholder="500000"
                @update:model-value="quotaDivisorField.update"
              />
            </FormField>

            <FormField label="默认价格（USD/张）">
              <template #label-extra>
                <HelpTip text="模型价格表缺模型时的兜底单价；留空 = 费用未知，不做预筛。单位 USD/张。" />
              </template>
              <Input
                :model-value="defaultPriceUsdInput"
                type="number"
                step="0.01"
                block
                :placeholder="String(meta.defaultPriceUsd)"
                @update:model-value="defaultPriceUsdInput = String($event)"
              />
            </FormField>

            <FormField label="模型价格表（JSON）" class="sm:col-span-2">
              <template #label-extra>
                <HelpTip text="模型 → USD/张，例如 {&quot;gpt-image-2&quot;: 0.02}。空对象 = 全部按默认价格。" />
              </template>
              <textarea
                :model-value="modelPricesText"
                rows="4"
                class="ui-textarea-sm font-mono"
                placeholder='{"gpt-image-2": 0.02}'
                @update:model-value="onModelPricesInput(String($event))"
              ></textarea>
              <p v-if="modelPricesError" class="nap-inline-error">{{ modelPricesError }}</p>
            </FormField>
          </div>
        </section>

        <!-- 账号策略 -->
        <section class="nap-card">
          <header class="nap-card__header">
            <span class="nap-card__icon" aria-hidden="true"><Icon icon="mdi:account-cog-outline" class="h-4 w-4" /></span>
            <div class="nap-card__headtext">
              <p class="nap-card__title">账号策略</p>
              <p class="nap-card__desc">未设置则用全局默认。开启下方「额度耗尽」后才会自动删除废号。</p>
            </div>
            <span class="nap-card__tag">override · probe</span>
          </header>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <FormField label="自动移除异常账号">
              <template #label-extra>
                <HelpTip text="三态：跟随全局 / 开启 / 关闭。写入 channels.<渠道> .auto_remove_invalid。" />
              </template>
              <GroupedSelectMenu
                :model-value="invalidPolicy"
                :options="triStateOptions"
                selected-indicator="none"
                :aria-label="`${meta.name} 自动移除异常账号`"
                block
                @update:model-value="setInvalidPolicy"
              />
            </FormField>
            <FormField label="自动移除额度耗尽账号">
              <template #label-extra>
                <HelpTip text="探活余额 &lt; 最便宜档会先标限流。本项开启后才会删除这类废号。" />
              </template>
              <GroupedSelectMenu
                :model-value="exhaustedPolicy"
                :options="triStateOptions"
                selected-indicator="none"
                :aria-label="`${meta.name} 自动移除额度耗尽账号`"
                block
                @update:model-value="setExhaustedPolicy"
              />
            </FormField>
            <FormField label="探活间隔">
              <template #label-extra>
                <HelpTip text="单位分钟。写入 channels.<渠道> .probe_interval_minutes，控制该渠道账号探活频率。" />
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
          <p class="nap-card__hint">
            全局默认（未单独设置时生效）：异常账号 {{ globalInvalidLabel }} · 额度耗尽 {{ globalExhaustedLabel }}
          </p>
        </section>

        <!-- Turnstile 注册兜底 -->
        <section class="nap-card">
          <header class="nap-card__header">
            <span class="nap-card__icon" aria-hidden="true"><Icon icon="mdi:shield-check-outline" class="h-4 w-4" /></span>
            <div class="nap-card__headtext">
              <p class="nap-card__title">注册 CF 挑战兜底</p>
              <p class="nap-card__desc">自动注册机遇到 Cloudflare Turnstile 时的处理方式。选择「关闭」即不启用。</p>
            </div>
            <span class="nap-card__tag">registration</span>
          </header>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <FormField label="挑战模式">
              <template #label-extra>
                <HelpTip text="none=关闭；detect=探测上游是否要求 Turnstile；manual=手动填 sitekey/token；flaresolverr=走 FlareSolverr 求解。" />
              </template>
              <GroupedSelectMenu
                :model-value="turnstileMode"
                :options="turnstileModeOptions"
                selected-indicator="none"
                :aria-label="`${meta.name} 注册挑战模式`"
                block
                @update:model-value="setTurnstileMode"
              />
            </FormField>

            <FormField label="Site Key">
              <template #label-extra>
                <HelpTip text="manual / flaresolverr / detect 求解时使用的 Turnstile sitekey。" />
              </template>
              <Input
                v-model.trim="turnstileSitekey"
                block
                root-class="font-mono"
                placeholder="0x4AAAA..."
              />
            </FormField>

            <FormField
              v-if="turnstileMode === 'detect'"
              label="求解方式"
              class="sm:col-span-2"
            >
              <template #label-extra>
                <HelpTip text="探测到上游要求 Turnstile 时采用哪种方式求解：本地镜像 Solver / 手动 Token / FlareSolverr。" />
              </template>
              <GroupedSelectMenu
                :model-value="turnstileSolver"
                :options="turnstileSolverOptions"
                selected-indicator="none"
                :aria-label="`${meta.name} 注册挑战求解方式`"
                block
                @update:model-value="setTurnstileSolver"
              />
            </FormField>

            <FormField
              v-if="showManualToken"
              label="手动 Token"
              class="sm:col-span-2"
            >
              <template #label-extra>
                <HelpTip text="manual 模式或 detect 求解方式为「手动 Token」时预填的 turnstile token（可选）。" />
              </template>
              <Input
                v-model.trim="turnstileManualToken"
                block
                root-class="font-mono"
                placeholder="手动粘贴 turnstile token"
              />
            </FormField>

            <FormField
              v-if="showFlaresolverrUrl"
              label="FlareSolverr URL"
              class="sm:col-span-2"
            >
              <template #label-extra>
                <HelpTip text="flaresolverr 模式或 detect 求解方式为 FlareSolverr 时的求解服务地址，例如 http://flaresolverr:8191。" />
              </template>
              <Input
                v-model.trim="turnstileFlaresolverrUrl"
                block
                root-class="font-mono"
                placeholder="http://flaresolverr:8191"
              />
            </FormField>
          </div>
          <p v-if="showLocalSolverHint" class="nap-card__hint">
            求解方式为「本地镜像 Solver」：探测命中后复用全局系统设置中的镜像打码服务（设置 → Turnstile 打码），注册出口复用注册页所选代理；无需在此填写 Token 或 FlareSolverr 地址。
          </p>
        </section>

        <SurfaceBox tone="muted" density="compact" class="text-xs leading-5 text-muted-foreground">
          账号请在「注册机」选择渠道 {{ meta.name }}，或在「账号管理」以 source_type = {{ channelId }} 录入（token 作凭证）。
          本页配置写入 channels.{{ channelId }}.*（Base URL 键为 control_base / api_base，与认证层契约一致）；旧版本平铺键仅兼容读取，保存后不再反向写平铺。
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
  /** 渠道 id：'elss' | 'tokshub'（恒为 tokshub，绝不写 toks） */
  channelId: string
}>()

/** 各 new-api 渠道的展示元信息与默认值（与认证层 _KNOWN_SITES 对齐） */
const CHANNEL_META: Record<string, {
  name: string
  icon: string
  controlBase: string
  apiBase: string
  defaultModel: string
  upstreamModel: string
  defaultPriceUsd: number
  quotaDivisor: number
}> = {
  elss: {
    name: 'ELSS',
    icon: 'mdi:image-outline',
    controlBase: 'https://elss.ai/api',
    apiBase: 'https://api.elss.ai',
    defaultModel: 'elss-gpt-image-2',
    upstreamModel: 'gpt-image-2',
    defaultPriceUsd: 0.02,
    quotaDivisor: 500000,
  },
  tokshub: {
    name: 'ToksHub',
    icon: 'mdi:image-multiple-outline',
    controlBase: 'https://tokshub.com/api',
    apiBase: 'https://api.tokshub.com',
    defaultModel: 'tokshub-gpt-image-2',
    upstreamModel: 'gpt-image-2',
    defaultPriceUsd: 0.19,
    quotaDivisor: 500000,
  },
}

const meta = computed(() => CHANNEL_META[props.channelId] || CHANNEL_META.elss)

const entry = computed(() => props.settings.channels?.[props.channelId] || null)

function ensureChannelEntry(): ChannelSettingsEntry {
  if (!props.settings.channels || typeof props.settings.channels !== 'object') {
    props.settings.channels = {}
  }
  if (!props.settings.channels[props.channelId]) {
    props.settings.channels[props.channelId] = {}
  }
  return props.settings.channels[props.channelId]
}

function setEnabled(value: boolean) {
  ensureChannelEntry().enabled = value
}

const triStateOptions = [
  { label: '跟随全局', value: 'follow' },
  { label: '开启', value: 'on' },
  { label: '关闭', value: 'off' },
]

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

const invalidPolicy = computed(() => triStateFrom(entry.value?.auto_remove_invalid))
const exhaustedPolicy = computed(() => triStateFrom(entry.value?.auto_remove_exhausted))

function setInvalidPolicy(value: string | number) {
  applyTriState('auto_remove_invalid', String(value))
}

function setExhaustedPolicy(value: string | number) {
  applyTriState('auto_remove_exhausted', String(value))
}

const globalInvalidLabel = computed(() => (props.settings.auto_remove_invalid_accounts ? '开' : '关'))
const globalExhaustedLabel = computed(() => (props.settings.auto_remove_rate_limited_accounts ? '开' : '关'))

const defaultModelSuggestions = computed(() => [meta.value.defaultModel])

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

const genTimeoutField = createNumberField(
  () => Number(entry.value?.gen_timeout_sec ?? 180),
  (value) => { ensureChannelEntry().gen_timeout_sec = value },
  { integer: true, min: 1, fallback: 180 },
)

const retryMaxField = createNumberField(
  () => Number(entry.value?.retry_max_attempts ?? 3),
  (value) => { ensureChannelEntry().retry_max_attempts = value },
  { integer: true, min: 1, fallback: 3 },
)

const creditsTtlField = createNumberField(
  () => Number(entry.value?.credits_ttl_minutes ?? 30),
  (value) => { ensureChannelEntry().credits_ttl_minutes = value },
  { integer: true, min: 1, fallback: 30 },
)

const quotaDivisorField = createNumberField(
  () => Number(entry.value?.quota_divisor ?? meta.value.quotaDivisor),
  (value) => { ensureChannelEntry().quota_divisor = value },
  { integer: true, min: 1, fallback: 500000 },
)

const probeIntervalField = createNumberField(
  () => Number(entry.value?.probe_interval_minutes ?? 30),
  (value) => { ensureChannelEntry().probe_interval_minutes = value },
  { integer: true, min: 1, fallback: 30 },
)

const controlBaseProxy = computed({
  get: () => String(entry.value?.control_base || ''),
  set: (value: string) => {
    const target = ensureChannelEntry()
    const trimmed = value.trim().replace(/\/+$/, '')
    if (trimmed) target.control_base = trimmed
    else delete target.control_base
  },
})

const apiBaseProxy = computed({
  get: () => String(entry.value?.api_base || ''),
  set: (value: string) => {
    const target = ensureChannelEntry()
    const trimmed = value.trim().replace(/\/+$/, '')
    if (trimmed) target.api_base = trimmed
    else delete target.api_base
  },
})

const defaultModelProxy = computed({
  get: () => String(entry.value?.default_model || ''),
  set: (value: string) => { ensureChannelEntry().default_model = value.trim() },
})

const upstreamModelProxy = computed({
  get: () => String(entry.value?.upstream_model || ''),
  set: (value: string) => { ensureChannelEntry().upstream_model = value.trim() },
})

const defaultPriceUsdInput = computed({
  get: () => {
    const value = entry.value?.default_price_usd
    return value == null ? '' : String(value)
  },
  set: (value: string) => {
    const trimmed = String(value || '').trim()
    const target = ensureChannelEntry()
    if (!trimmed) {
      target.default_price_usd = null
      return
    }
    const num = Number(trimmed)
    if (Number.isFinite(num) && num >= 0) target.default_price_usd = num
  },
})

const modelPricesText = ref('')
const modelPricesError = ref('')

watch(
  () => entry.value?.model_prices,
  (value) => {
    // 若 textarea 当前内容已解析为同一份价格表，不打断用户输入（避免光标跳动/重排）
    const currentText = modelPricesText.value.trim()
    if (currentText) {
      try {
        const parsed = JSON.parse(currentText)
        if (JSON.stringify(parsed) === JSON.stringify(value)) return
      } catch {
        /* 解析失败则回落重排 */
      }
    }
    const next = value && typeof value === 'object' && Object.keys(value).length
      ? JSON.stringify(value, null, 2)
      : ''
    if (modelPricesText.value !== next) modelPricesText.value = next
  },
  { immediate: true },
)

function onModelPricesInput(value: string) {
  modelPricesText.value = value
  const text = value.trim()
  const target = ensureChannelEntry()
  if (!text) {
    target.model_prices = {}
    modelPricesError.value = ''
    return
  }
  try {
    const parsed = JSON.parse(text)
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      const prices: Record<string, number> = {}
      for (const [key, val] of Object.entries(parsed)) {
        const name = String(key || '').trim()
        const num = Number(val)
        if (!name || !Number.isFinite(num) || num < 0) continue
        prices[name] = num
      }
      target.model_prices = prices
      modelPricesError.value = ''
    } else {
      modelPricesError.value = '需为 JSON 对象，如 {"gpt-image-2": 0.02}'
    }
  } catch {
    modelPricesError.value = 'JSON 格式错误'
  }
}

const turnstileModeOptions = [
  { label: '关闭', value: 'none' },
  { label: '探测', value: 'detect' },
  { label: '手动', value: 'manual' },
  { label: 'FlareSolverr', value: 'flaresolverr' },
]

const turnstileMode = computed(() => entry.value?.turnstile || 'none')

function setTurnstileMode(value: string | number) {
  const mode = String(value || '').toLowerCase()
  const target = ensureChannelEntry()
  target.turnstile = ['none', 'detect', 'manual', 'flaresolverr'].includes(mode)
    ? mode as NonNullable<ChannelSettingsEntry['turnstile']>
    : 'none'
  // detect：求解方式默认并保存 local（镜像 solver）
  if (target.turnstile === 'detect' && !target.turnstile_solver) {
    target.turnstile_solver = 'local'
  }
}

const turnstileSitekey = computed({
  get: () => String(entry.value?.turnstile_site_key || ''),
  set: (value: string) => { ensureChannelEntry().turnstile_site_key = String(value || '') },
})

const turnstileManualToken = computed({
  get: () => String(entry.value?.turnstile_manual_token || ''),
  set: (value: string) => { ensureChannelEntry().turnstile_manual_token = String(value || '') },
})

const turnstileFlaresolverrUrl = computed({
  get: () => String(entry.value?.flaresolverr_url || ''),
  set: (value: string) => { ensureChannelEntry().flaresolverr_url = String(value || '') },
})

/** detect 命中的求解方式选项：local=镜像 solver（默认）；manual=手动 token；flaresolverr=FlareSolverr */
const turnstileSolverOptions = [
  { label: '本地镜像 Solver', value: 'local' },
  { label: '手动 Token', value: 'manual' },
  { label: 'FlareSolverr', value: 'flaresolverr' },
]

const turnstileSolver = computed<string>({
  get: () => {
    const value = entry.value?.turnstile_solver
    if (value && ['local', 'manual', 'flaresolverr'].includes(value)) return value
    // detect 模式下未设求解方式时默认 local（镜像 solver）
    return turnstileMode.value === 'detect' ? 'local' : ''
  },
  set: (value: string) => {
    const solver = String(value || '').toLowerCase()
    const target = ensureChannelEntry()
    target.turnstile_solver = ['local', 'manual', 'flaresolverr'].includes(solver)
      ? solver as NonNullable<ChannelSettingsEntry['turnstile_solver']>
      : ''
  },
})

function setTurnstileSolver(value: string | number) {
  turnstileSolver.value = String(value || '')
}

/** 手动 Token：顶层 manual，或 detect + 子策略 manual 时展示 */
const showManualToken = computed(() => {
  if (turnstileMode.value === 'manual') return true
  if (turnstileMode.value === 'detect') return turnstileSolver.value === 'manual'
  return false
})

/** FlareSolverr URL：顶层 flaresolverr，或 detect + 子策略 flaresolverr 时展示 */
const showFlaresolverrUrl = computed(() => {
  if (turnstileMode.value === 'flaresolverr') return true
  if (turnstileMode.value === 'detect') return turnstileSolver.value === 'flaresolverr'
  return false
})

/** detect + 本地镜像 Solver：提示复用全局镜像打码服务与注册代理 */
const showLocalSolverHint = computed(() => (
  turnstileMode.value === 'detect' && turnstileSolver.value === 'local'
))
</script>

<style scoped>
.nap-panel {
  width: 100%;
  max-width: none;
}

.nap-stack {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

/* 渠道总开关：对齐 Firefly/Vivify Bauhaus 墨线卡片 */
.nap-hero {
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 14px 16px;
  border: 2px solid var(--bauhaus-line-soft);
  border-radius: var(--radius);
  background: hsl(var(--card));
  transition: border-color 0.15s ease, box-shadow 0.15s ease, background 0.15s ease;
}
.nap-hero--on {
  border-color: var(--bauhaus-ink);
  box-shadow: var(--shadow-hard-sm);
}
.nap-hero__icon {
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
.nap-hero--on .nap-hero__icon {
  background: hsl(var(--primary));
  color: hsl(var(--primary-foreground));
}
.nap-hero__text {
  min-width: 0;
  flex: 1;
}
.nap-hero__title {
  margin: 0;
  font-size: 14px;
  font-weight: 700;
  color: hsl(var(--foreground));
}
.nap-hero__desc {
  margin: 2px 0 0;
  font-size: 12px;
  line-height: 1.5;
  color: hsl(var(--muted-foreground));
}
.nap-hero__control {
  flex-shrink: 0;
}

/* 分区卡片 */
.nap-card {
  padding: 14px 16px;
  border: 2px solid var(--bauhaus-ink);
  border-radius: var(--radius);
  background: hsl(var(--card));
  box-shadow: var(--shadow-hard-sm);
}
.nap-card__header {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-bottom: 12px;
  padding-bottom: 10px;
  border-bottom: 1px solid var(--bauhaus-line-soft);
}
.nap-card__icon {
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
.nap-card__headtext {
  min-width: 0;
  flex: 1;
}
.nap-card__title {
  margin: 0;
  font-size: 13px;
  font-weight: 700;
  color: hsl(var(--foreground));
}
.nap-card__desc {
  margin: 1px 0 0;
  font-size: 12px;
  line-height: 1.45;
  color: hsl(var(--muted-foreground));
}
.nap-card__tag {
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
.nap-card__hint {
  margin: 10px 0 0;
  font-size: 11px;
  line-height: 1.45;
  color: hsl(var(--muted-foreground));
}

.nap-inline-error {
  margin: 6px 0 0;
  font-size: 12px;
  line-height: 1.45;
  color: var(--bauhaus-red, #ff4d4d);
}

html[data-theme='dark'] .nap-card,
html[data-theme='dark'] .nap-hero {
  background: var(--bauhaus-card);
}
html[data-theme='dark'] .nap-hero--on,
html[data-theme='dark'] .nap-card {
  box-shadow: var(--shadow-hard-soft);
}
</style>

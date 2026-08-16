<template>
  <div class="grid gap-4 xl:grid-cols-3">
    <div class="space-y-4 xl:col-span-2">
      <FormSection collapsible icon="mdi:sort-ascending" title="求解策略" subtitle="跨渠道共享的打码顺序与出站方式。">
        <div class="settings-block-stack">
          <section class="settings-block">
            <header class="settings-block__header">
              <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:sitemap-outline" /></span>
              <div class="settings-block__headtext">
                <p class="settings-block__title">求解顺序</p>
                <p class="settings-block__desc">本地 solver 与云端打码的先后关系。</p>
              </div>
            </header>
            <FormField label="求解顺序">
              <div class="w-full">
                <GroupedSelectMenu
                  :model-value="turnstile.solve_order"
                  :options="solveOrderOptions"
                  selected-indicator="none"
                  aria-label="Turnstile 求解顺序"
                  block
                  @update:model-value="turnstile.solve_order = String($event)"
                />
              </div>
            </FormField>
            <p class="settings-block__note">
              {{ solveOrderHint }}
            </p>
          </section>

          <section class="settings-block">
            <header class="settings-block__header">
              <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:transit-connection-variant" /></span>
              <div class="settings-block__headtext">
                <p class="settings-block__title">出站代理</p>
                <p class="settings-block__desc">打码请求经过的代理；本地 solver 与云端 API 都生效。</p>
              </div>
            </header>
            <FormField label="Solver 代理">
              <template #label-extra>
                <HelpTip text="三态：留空 = 直连；可填 http/socks5 代理（如 http://127.0.0.1:7890）；也可填代理组节点（group:代理组ID）走 WARP 池。" />
              </template>
              <Input
                v-model.trim="turnstile.solver_proxy"
                block
                root-class="font-mono"
                placeholder="留空=直连；可填 http/socks5 代理或 WARP 池节点"
              />
            </FormField>
          </section>
        </div>
      </FormSection>

      <FormSection collapsible icon="mdi:server-network" title="本地 Solver" subtitle="自建 solver 服务，多地址线程竞速。">
        <div class="settings-block-stack">
          <section class="settings-block">
            <header class="settings-block__header">
              <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:lan-connect" /></span>
              <div class="settings-block__headtext">
                <p class="settings-block__title">Solver 地址</p>
                <p class="settings-block__desc">每行一个，多个地址会并发竞速取最快。</p>
              </div>
            </header>
            <FormField label="本地 Solver 地址">
              <textarea
                v-model="solverUrlsText"
                rows="4"
                class="ui-textarea-sm font-mono"
                placeholder="http://127.0.0.1:5072"
              ></textarea>
            </FormField>
            <p class="settings-block__note">
              默认 <span class="font-mono">http://127.0.0.1:5072</span>；容器内部署填写
              <span class="font-mono">http://jovemage-solver:5072</span>。
            </p>
          </section>
        </div>
      </FormSection>

      <FormSection collapsible icon="mdi:cloud-key-outline" title="云端打码" subtitle="CapSolver / YesCaptcha 密钥，作为本地 solver 的兜底。">
        <div class="settings-block-stack">
          <section class="settings-block">
            <header class="settings-block__header">
              <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:key-outline" /></span>
              <div class="settings-block__headtext">
                <p class="settings-block__title">云端密钥</p>
                <p class="settings-block__desc">密钥不回传明文；留空表示不修改，可单独清除。</p>
              </div>
            </header>
            <div class="grid grid-cols-1 gap-3 md:grid-cols-2">
              <FormField label="CapSolver Key">
                <div class="flex flex-col gap-2 sm:flex-row">
                  <Input
                    v-model="capsolverKeyField"
                    type="password"
                    block
                    root-class="font-mono"
                    :placeholder="capsolverKeyPlaceholder"
                  />
                  <Button
                    v-if="showCapsolverClear"
                    size="sm"
                    variant="outline"
                    root-class="shrink-0"
                    @click="clearCapsolverKey"
                  >
                    清除
                  </Button>
                </div>
                <p v-if="capsolverClearNote" class="mt-1 text-[11px] text-amber-600 dark:text-amber-400">
                  {{ capsolverClearNote }}
                </p>
              </FormField>

              <FormField label="YesCaptcha Key">
                <div class="flex flex-col gap-2 sm:flex-row">
                  <Input
                    v-model="yescaptchaKeyField"
                    type="password"
                    block
                    root-class="font-mono"
                    :placeholder="yescaptchaKeyPlaceholder"
                  />
                  <Button
                    v-if="showYescaptchaClear"
                    size="sm"
                    variant="outline"
                    root-class="shrink-0"
                    @click="clearYescaptchaKey"
                  >
                    清除
                  </Button>
                </div>
                <p v-if="yescaptchaClearNote" class="mt-1 text-[11px] text-amber-600 dark:text-amber-400">
                  {{ yescaptchaClearNote }}
                </p>
              </FormField>
            </div>
          </section>
        </div>
      </FormSection>
    </div>

    <FormSection collapsible icon="mdi:heart-pulse" title="诊断" subtitle="探活与真实试解，不改配置。">
      <div class="settings-block-stack">
        <section class="settings-block settings-block--status">
          <header class="settings-block__header">
            <div class="settings-block__headtext">
              <p class="settings-block__title">连通性</p>
              <p class="settings-block__desc">读取已保存的求解配置逐一探测。</p>
            </div>
          </header>
          <div class="flex flex-wrap items-center gap-2">
            <Button size="sm" variant="outline" :disabled="healthLoading || testLoading" @click="checkHealth">
              {{ healthLoading ? '探测中...' : '探活' }}
            </Button>
            <Button size="sm" variant="outline" :disabled="testLoading || healthLoading" @click="testSolve">
              {{ testLoading ? '试解中...' : '试解一次' }}
            </Button>
          </div>

          <div v-if="healthResults.length" class="mt-3 space-y-1.5">
            <div
              v-for="item in healthResults"
              :key="item.url"
              class="settings-list-row settings-list-row--health"
            >
              <div class="flex min-w-0 items-center gap-2">
                <span
                  class="h-2 w-2 shrink-0 rounded-full"
                  :class="item.ok ? 'bg-emerald-500' : 'bg-rose-500'"
                />
                <span class="truncate font-mono text-xs text-foreground">{{ item.url }}</span>
              </div>
              <div class="shrink-0 text-xs text-muted-foreground">
                <span :class="item.ok ? 'settings-tone-ok' : 'settings-tone-bad'">
                  {{ item.ok ? '可用' : '不可用' }}
                </span>
                <template v-if="!item.ok && item.status">
                  · {{ item.status === 'unreachable' ? '连接失败' : item.status }}
                </template>
                <template v-if="healthRateText(item)">
                  · {{ healthRateText(item) }}
                </template>
              </div>
            </div>
          </div>
          <StateBlock v-else-if="healthError" compact dashed>
            {{ healthError }}
          </StateBlock>
          <p v-else-if="healthChecked" class="mt-3 text-xs leading-5 text-muted-foreground">
            已探测，未返回可用结果，请检查 Solver 服务是否启动。
          </p>
        </section>

        <section class="settings-block">
          <header class="settings-block__header">
            <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:flask-outline" /></span>
            <div class="settings-block__headtext">
              <p class="settings-block__title">试解</p>
              <p class="settings-block__desc">对 Cloudflare Turnstile demo 真实求解一次，消耗一次额度。</p>
            </div>
          </header>
          <div v-if="testResult" class="settings-result-box">
            <p :class="testResult.ok ? 'settings-tone-ok' : 'settings-tone-bad'">
              {{ testResultText }}
            </p>
            <p v-if="testResult.error && testResult.ok === false" class="mt-1 break-all settings-tone-bad">
              {{ testResult.error }}
            </p>
          </div>
        </section>
      </div>
    </FormSection>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { Button, FormField, HelpTip, Input } from 'nanocat-ui'
import { Icon } from '@iconify/vue'
import FormSection from '@/components/ai/FormSection.vue'
import GroupedSelectMenu from '@/components/ui/GroupedSelectMenu.vue'
import StateBlock from '@/components/ai/StateBlock.vue'
import { solverApi, type SolverHealthItem, type SolverTestResult } from '@/api/solver'
import { useConfirmDialog } from '@/composables/useConfirmDialog'
import { useToast } from '@/composables/useToast'
import type { Settings } from '@/types/api'

type TurnstileSettings = Settings['turnstile']

const props = defineProps<{
  turnstile: TurnstileSettings
  requireSavedSettings: (actionLabel: string) => boolean
}>()

const toast = useToast()
const confirmDialog = useConfirmDialog()

const healthLoading = ref(false)
const healthChecked = ref(false)
const healthError = ref('')
const healthResults = ref<SolverHealthItem[]>([])
const testLoading = ref(false)
const testResult = ref<SolverTestResult | null>(null)

const solveOrderOptions = [
  { label: '本地优先', value: 'local_then_cloud' },
  { label: '云端优先', value: 'cloud_then_local' },
  { label: '仅本地', value: 'local_only' },
  { label: '仅云端', value: 'cloud_only' },
]

const solveOrderDescriptions: Record<string, string> = {
  local_then_cloud: '先并发请求本地 solver；全部失败再用云端兜底。',
  cloud_then_local: '先请求云端打码；失败再退回本地 solver。',
  local_only: '只用本地 solver，不消耗云端额度。',
  cloud_only: '只用云端打码（CapSolver → YesCaptcha），跳过本地。',
}

const solveOrderHint = computed(() => (
  solveOrderDescriptions[String(props.turnstile.solve_order || '')]
  || solveOrderDescriptions.local_then_cloud
))

// 本地 solver 地址：多行/CSV 输入 ↔ 数组。输入过程只做拆分与去空白，
// 不去尾斜杠/不丢空行（避免打断输入）；归一化交给保存路径 serializeTurnstile。
const solverUrlsText = computed({
  get: () => (props.turnstile.solver_urls || []).join('\n'),
  set: (value: string) => {
    props.turnstile.solver_urls = String(value || '').split(/[\n,]+/).map((item) => item.trim())
  },
})

// CapSolver Key：掩码 `***` 仅作占位，不回写；留空不修改；显式清除走 *_clear
const capsolverKeyField = computed({
  get: () => props.turnstile.capsolver_key,
  set: (value: string) => {
    props.turnstile.capsolver_key = value
    if (String(value || '').trim() && props.turnstile.capsolver_key_clear) {
      props.turnstile.capsolver_key_clear = false
    }
  },
})

const capsolverKeyPlaceholder = computed(() => {
  if (props.turnstile.capsolver_key_clear) return '已标记清除，保存后移除'
  return props.turnstile.capsolver_key_set ? '***（已保存，留空不修改）' : '填写 CapSolver Key'
})

const showCapsolverClear = computed(() => (
  Boolean(props.turnstile.capsolver_key_set && !props.turnstile.capsolver_key_clear)
))

const capsolverClearNote = computed(() => (
  props.turnstile.capsolver_key_clear ? '保存设置后将从云端移除该密钥。' : ''
))

function clearCapsolverKey() {
  props.turnstile.capsolver_key = ''
  props.turnstile.capsolver_key_clear = true
}

// YesCaptcha Key：同上
const yescaptchaKeyField = computed({
  get: () => props.turnstile.yescaptcha_key,
  set: (value: string) => {
    props.turnstile.yescaptcha_key = value
    if (String(value || '').trim() && props.turnstile.yescaptcha_key_clear) {
      props.turnstile.yescaptcha_key_clear = false
    }
  },
})

const yescaptchaKeyPlaceholder = computed(() => {
  if (props.turnstile.yescaptcha_key_clear) return '已标记清除，保存后移除'
  return props.turnstile.yescaptcha_key_set ? '***（已保存，留空不修改）' : '填写 YesCaptcha Key'
})

const showYescaptchaClear = computed(() => (
  Boolean(props.turnstile.yescaptcha_key_set && !props.turnstile.yescaptcha_key_clear)
))

const yescaptchaClearNote = computed(() => (
  props.turnstile.yescaptcha_key_clear ? '保存设置后将从云端移除该密钥。' : ''
))

function clearYescaptchaKey() {
  props.turnstile.yescaptcha_key = ''
  props.turnstile.yescaptcha_key_clear = true
}

function healthRateText(item: SolverHealthItem): string {
  const stats = item.stats
  if (!stats || typeof stats !== 'object') return ''
  const total = Number(stats.total || 0)
  if (total <= 0) return ''
  const successes = Number(stats.successes || 0)
  const rate = typeof stats.success_rate === 'number'
    ? Number(stats.success_rate)
    : (successes / total) * 100
  return `成功率 ${Number.isFinite(rate) ? rate.toFixed(0) : '0'}%（${successes}/${total}）`
}

const testResultText = computed(() => {
  const result = testResult.value
  if (!result) return ''
  if (result.ok) {
    const parts = ['试解成功']
    if (typeof result.elapsed_ms === 'number') parts.push(`${result.elapsed_ms} ms`)
    if (typeof result.token_len === 'number') parts.push(`token ${result.token_len} 位`)
    return parts.join(' · ')
  }
  return `试解失败：${result.error || '未知错误'}`
})

async function checkHealth() {
  if (!props.requireSavedSettings('探活')) return
  healthLoading.value = true
  healthChecked.value = false
  healthError.value = ''
  healthResults.value = []
  try {
    const response = await solverApi.health()
    healthResults.value = Array.isArray(response.results) ? response.results : []
    healthChecked.value = true
  } catch (error: any) {
    healthError.value = error.message || '探活失败'
    toast.error(healthError.value)
  } finally {
    healthLoading.value = false
  }
}

async function testSolve() {
  if (!props.requireSavedSettings('试解一次')) return
  const confirmed = await confirmDialog.ask({
    title: '确认试解',
    message: '即将使用已保存的求解配置对 Cloudflare Turnstile demo 发起一次真实求解，可能消耗云端额度。是否继续？',
    confirmText: '开始试解',
    cancelText: '取消',
  })
  if (!confirmed) return

  testLoading.value = true
  testResult.value = null
  try {
    const response = await solverApi.testSolve()
    testResult.value = response
    if (response.ok) toast.success('试解成功')
    else toast.warning(response.error || '试解失败')
  } catch (error: any) {
    testResult.value = { ok: false, error: error.message || '试解失败' }
    toast.error(error.message || '试解失败')
  } finally {
    testLoading.value = false
  }
}
</script>

<style scoped>
.settings-list-row--health {
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
}
</style>

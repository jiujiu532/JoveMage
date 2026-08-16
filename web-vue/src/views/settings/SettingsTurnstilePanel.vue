<template>
  <div class="grid gap-4 xl:grid-cols-[minmax(0,1fr)_22rem]">
    <FormSection icon="mdi:shield-check-outline" title="本地 Turnstile Solver" subtitle="注册地址由“注册”页面的代理池选择，solver 会自动继承同一出口。">
      <div class="space-y-5">

        <FormField label="本地 Solver 地址">
          <textarea
            v-model="solverUrlsText"
            rows="4"
            class="ui-textarea-sm font-mono"
            placeholder="http://127.0.0.1:5072"
          ></textarea>
        </FormField>
        <p class="text-xs leading-5 text-muted-foreground">
          每行一个地址。配置多个地址时会并发竞速并使用最先成功的节点。默认
          <span class="font-mono">http://127.0.0.1:5072</span>；容器内部署填写
          <span class="font-mono">http://jovemage-solver:5072</span>。
        </p>
      </div>
    </FormSection>

    <FormSection icon="mdi:stethoscope" title="诊断" subtitle="验证当前本地 solver 服务，不修改配置。">
      <div class="space-y-4">
        <div class="flex flex-wrap gap-2">
          <Button size="sm" variant="outline" :disabled="healthLoading || testLoading" @click="checkHealth">
            {{ healthLoading ? '探测中...' : '探活' }}
          </Button>
          <Button size="sm" variant="outline" :disabled="testLoading || healthLoading" @click="testSolve">
            {{ testLoading ? '试解中...' : '试解一次' }}
          </Button>
        </div>

        <div v-if="healthResults.length" class="space-y-1.5">
          <div v-for="item in healthResults" :key="item.url" class="solver-health-row">
            <div class="flex min-w-0 items-center gap-2">
              <span class="h-2 w-2 shrink-0 rounded-full" :class="item.ok ? 'bg-emerald-500' : 'bg-rose-500'" />
              <span class="truncate font-mono text-xs text-foreground">{{ item.url }}</span>
            </div>
            <span class="shrink-0 text-xs" :class="item.ok ? 'settings-tone-ok' : 'settings-tone-bad'">
              {{ healthLabel(item) }}
            </span>
          </div>
        </div>
        <StateBlock v-else-if="healthError" compact dashed>{{ healthError }}</StateBlock>
        <p v-else-if="healthChecked" class="text-xs leading-5 text-muted-foreground">
          未返回可用节点，请确认本地 solver 已启动并且地址可访问。
        </p>

        <div v-if="testResult" class="solver-result">
          <p :class="testResult.ok ? 'settings-tone-ok' : 'settings-tone-bad'">{{ testResultText }}</p>
          <p v-if="testResult.error && testResult.ok === false" class="mt-1 break-all settings-tone-bad">
            {{ testResult.error }}
          </p>
        </div>
        <p class="text-xs leading-5 text-muted-foreground">
          试解使用当前 solver 自身出口，只验证服务可用性，不代表某次注册任务的代理出口。
        </p>
      </div>
    </FormSection>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { Button, FormField } from 'nanocat-ui'
import FormSection from '@/components/ai/FormSection.vue'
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

const solverUrlsText = computed({
  get: () => (props.turnstile.solver_urls || []).join('\n'),
  set: (value: string) => {
    props.turnstile.solver_urls = String(value || '').split(/[\n,]+/).map((item) => item.trim())
  },
})

function healthLabel(item: SolverHealthItem): string {
  if (item.ok) {
    const total = Number(item.stats?.total || 0)
    if (total <= 0) return '可用'
    return `可用 ${Number(item.stats?.successes || 0)}/${total}`
  }
  if (item.status === 'unreachable') return '连接失败'
  const httpStatus = /^http_(\d+)$/.exec(String(item.status || ''))
  if (httpStatus) return `HTTP ${httpStatus[1]}`
  return item.status ? `状态 ${item.status}` : '不可用'
}

const testResultText = computed(() => {
  const result = testResult.value
  if (!result) return ''
  if (!result.ok) return `试解失败：${result.error || '未知错误'}`
  const parts = ['试解成功']
  if (typeof result.elapsed_ms === 'number') parts.push(`${result.elapsed_ms} ms`)
  if (typeof result.token_len === 'number') parts.push(`token ${result.token_len} 位`)
  return parts.join(' · ')
})

async function checkHealth() {
  if (!props.requireSavedSettings('探活')) return
  testResult.value = null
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
    message: '即将让当前本地 solver 对 Cloudflare Turnstile demo 发起一次真实试解。该结果只验证 solver 当前出口，不代表某次注册任务的代理出口。是否继续？',
    confirmText: '开始试解',
    cancelText: '取消',
  })
  if (!confirmed) return

  testLoading.value = true
  healthChecked.value = false
  healthError.value = ''
  healthResults.value = []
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
.solver-health-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 0;
}

.solver-result {
  padding-top: 12px;
  border-top: 1px solid hsl(var(--border));
  font-size: 12px;
  line-height: 1.5;
}
</style>

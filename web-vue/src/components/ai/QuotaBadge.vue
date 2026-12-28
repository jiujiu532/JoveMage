<template>
  <span
    class="quota-badge inline-flex min-w-[2.75rem] items-center justify-center border px-2.5 py-1 font-mono text-xs font-semibold leading-none tabular-nums"
    :class="quotaClass"
    :title="quotaTitle"
  >
    {{ quotaText }}
  </span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { Account } from '@/api/accounts'
import {
  accountNumericBalance,
  accountQuotaText,
  accountUsesCreditsMeter,
  resolveAccountQuotaState,
} from '@/views/accounts/viewUtils'

const props = defineProps<{
  account: Account
}>()

const quotaState = computed(() => resolveAccountQuotaState(props.account))
const quotaValue = computed(() => accountNumericBalance(props.account) ?? 0)
const usesCredits = computed(() => accountUsesCreditsMeter(props.account))
const quotaText = computed(() => accountQuotaText(props.account))

const quotaTitle = computed(() => {
  switch (quotaState.value) {
    case 'known_positive':
      return `已知可用余额：${quotaText.value}`
    case 'known_zero':
      return '远程已确认余额为 0（额度已耗尽）'
    case 'unknown':
      return '未知额度：上游不返回数值余额，以请求实际执行结果为准'
    case 'unconfirmed':
      return '待确认：本地尚未经过远程探活确认，可点击「探活刷新额度」拉取'
    default:
      return quotaText.value
  }
})

const quotaClass = computed(() => {
  if (quotaState.value === 'unknown') return 'quota-badge--muted'
  if (quotaState.value === 'unconfirmed') return 'quota-badge--unconfirmed'
  if (quotaState.value === 'known_zero' || quotaValue.value <= 0) return 'quota-badge--danger'
  const lowThreshold = usesCredits.value ? 10 : 3
  if (quotaValue.value <= lowThreshold) return 'quota-badge--warning'
  return 'quota-badge--success'
})
</script>

<style scoped>
.quota-badge {
  border-radius: var(--radius);
}

.quota-badge--muted {
  border-color: hsl(var(--border));
  background: hsl(var(--muted) / 0.4);
  color: hsl(var(--muted-foreground));
}

.quota-badge--unconfirmed {
  border-style: dashed;
  border-color: hsl(var(--tone-warning-border) / 0.65);
  background: transparent;
  color: hsl(var(--muted-foreground));
}

.quota-badge--success {
  border-color: color-mix(in srgb, var(--bauhaus-blue, #2d5da1) 40%, transparent);
  background: color-mix(in srgb, var(--bauhaus-blue, #2d5da1) 12%, transparent);
  color: var(--bauhaus-blue, #2d5da1);
}

.quota-badge--warning {
  border-color: hsl(var(--tone-warning-border) / 0.45);
  background: hsl(var(--tone-warning-bg));
  color: hsl(var(--tone-warning-foreground));
}

.quota-badge--danger {
  border-color: hsl(var(--tone-error-border) / 0.45);
  background: hsl(var(--tone-error-bg));
  color: hsl(var(--tone-error-foreground));
}

html[data-theme='dark'] .quota-badge--success {
  border-color: color-mix(in srgb, var(--bauhaus-blue, #3d8fd9) 45%, transparent);
  background: color-mix(in srgb, var(--bauhaus-blue, #3d8fd9) 18%, transparent);
  color: var(--bauhaus-blue, #3d8fd9);
}

html[data-theme='dark'] .quota-badge--warning {
  border-color: hsl(var(--tone-warning-border));
  background: hsl(var(--tone-warning-bg));
  color: hsl(var(--tone-warning-foreground));
}

html[data-theme='dark'] .quota-badge--danger {
  border-color: hsl(var(--tone-error-border));
  background: hsl(var(--tone-error-bg));
  color: hsl(var(--tone-error-foreground));
}

html[data-theme='dark'] .quota-badge--muted,
html[data-theme='dark'] .quota-badge--unconfirmed {
  border-color: var(--bauhaus-line-soft, #3d3d3d);
  color: var(--bauhaus-grey, #a3a3a3);
}
</style>

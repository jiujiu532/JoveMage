<template>
  <FormField :label="label">
    <template #label-extra>
      <div class="ip-list-textarea__meta">
        <HelpTip v-if="helpText" :text="helpText" />
        <span
          class="ip-list-textarea__count"
          :class="countBadgeClass"
        >
          {{ countBadgeText }}
        </span>
      </div>
    </template>

    <textarea
      :id="id"
      :value="modelValue"
      :rows="rows"
      :disabled="disabled"
      :placeholder="placeholder"
      :aria-invalid="hasErrors ? 'true' : undefined"
      :aria-label="label"
      class="ui-textarea-sm ip-list-textarea__input font-mono"
      :class="{ 'ip-list-textarea__input--invalid': hasErrors }"
      spellcheck="false"
      autocomplete="off"
      autocapitalize="off"
      @input="onInput"
    />

    <div
      v-if="hasErrors"
      role="alert"
      class="ip-list-textarea__errors"
    >
      <p
        v-for="err in visibleErrors"
        :key="`${err.line}-${err.reason}`"
        class="ip-list-textarea__error-item"
      >
        {{ err.message }}
      </p>
      <p v-if="hiddenErrorCount > 0" class="ip-list-textarea__error-more">
        另有 {{ hiddenErrorCount }} 行格式错误，请逐行修正后再提交。
      </p>
    </div>

    <p v-else-if="helperText" class="mt-1.5 text-[11px] leading-4 text-muted-foreground">
      {{ helperText }}
    </p>
  </FormField>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { FormField, HelpTip } from 'nanocat-ui'
import { parseAndValidateIpListText } from '@/lib/ipPolicyValidation'

/**
 * 共享多行 IPv4/IPv6/CIDR 输入与逐行实时校验组件。
 *
 * 约定（design.md §5）：
 * - 每行一条 IPv4 / IPv6 / CIDR；整框为空（或仅末尾换行）表示清空 `[]`；
 * - 绝不静默修剪用户输入，按字段名与 1-indexed 行号精确提示非法条目；
 * - 最终规范化与去重由服务端裁决并回显。
 */
const props = withDefaults(defineProps<{
  modelValue: string
  label: string
  fieldName?: string
  helpText?: string
  description?: string
  emptyHint?: string
  placeholder?: string
  rows?: number
  disabled?: boolean
  id?: string
}>(), {
  fieldName: '',
  helpText: '',
  description: '',
  emptyHint: '',
  placeholder: '每行填写一个 IPv4、IPv6 或 CIDR，例如：\n203.0.113.10\n10.0.0.0/8\n2001:db8::/32',
  rows: 4,
  disabled: false,
  id: undefined,
})

const emit = defineEmits<{
  (e: 'update:modelValue', value: string): void
}>()

const resolvedFieldName = computed(() => props.fieldName.trim() || props.label)
const validation = computed(() => parseAndValidateIpListText(props.modelValue, resolvedFieldName.value))
const hasErrors = computed(() => !validation.value.valid)

const MAX_VISIBLE_ERRORS = 6
const visibleErrors = computed(() => validation.value.errors.slice(0, MAX_VISIBLE_ERRORS))
const hiddenErrorCount = computed(() => Math.max(0, validation.value.errors.length - MAX_VISIBLE_ERRORS))

const countBadgeText = computed(() => {
  if (hasErrors.value) {
    return `${validation.value.errors.length} 行格式错误`
  }
  const count = validation.value.entries.length
  return count > 0 ? `${count} 条规则` : '空列表'
})

const countBadgeClass = computed(() => {
  if (hasErrors.value) return 'ip-list-textarea__count--error'
  if (validation.value.entries.length > 0) return 'ip-list-textarea__count--active'
  return 'ip-list-textarea__count--empty'
})

const helperText = computed(() => {
  if (validation.value.entries.length === 0 && props.emptyHint) {
    return props.emptyHint
  }
  return props.description
})

function onInput(event: Event) {
  const target = event.target as HTMLTextAreaElement | null
  emit('update:modelValue', target ? target.value : '')
}
</script>

<style scoped>
.ip-list-textarea__meta {
  display: inline-flex;
  align-items: center;
  gap: 0.45rem;
}

.ip-list-textarea__count {
  display: inline-flex;
  align-items: center;
  min-height: 1.2rem;
  padding: 0.08rem 0.45rem;
  border-radius: var(--radius, 2px);
  font-size: 11px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  line-height: 1.1;
  white-space: nowrap;
}

.ip-list-textarea__count--empty {
  border: 1px solid hsl(var(--border));
  background: hsl(var(--muted) / 0.45);
  color: hsl(var(--muted-foreground));
}

.ip-list-textarea__count--active {
  border: 1px solid color-mix(in srgb, var(--bauhaus-blue, #2d5da1) 40%, transparent);
  background: color-mix(in srgb, var(--bauhaus-blue, #2d5da1) 10%, transparent);
  color: var(--bauhaus-blue, #2d5da1);
}

.ip-list-textarea__count--error {
  border: 1px solid color-mix(in srgb, #dc2626 48%, transparent);
  background: color-mix(in srgb, #dc2626 10%, transparent);
  color: #b91c1c;
}

.ip-list-textarea__input {
  line-height: 1.5;
  tab-size: 2;
  white-space: pre;
  overflow-x: auto;
}

.ip-list-textarea__input--invalid {
  border-color: #dc2626 !important;
  box-shadow: 0 0 0 1px color-mix(in srgb, #dc2626 35%, transparent);
}

.ip-list-textarea__errors {
  margin-top: 0.4rem;
  padding: 0.5rem 0.65rem;
  border-radius: var(--radius, 2px);
  border: 1px solid color-mix(in srgb, #dc2626 42%, transparent);
  background: color-mix(in srgb, #dc2626 8%, transparent);
  display: flex;
  flex-direction: column;
  gap: 0.25rem;
}

.ip-list-textarea__error-item {
  font-size: 11px;
  line-height: 1.45;
  font-weight: 500;
  color: #b91c1c;
  word-break: break-word;
}

.ip-list-textarea__error-more {
  font-size: 11px;
  line-height: 1.4;
  color: hsl(var(--muted-foreground));
}

html[data-theme='dark'] .ip-list-textarea__count--active {
  border-color: color-mix(in srgb, #5ea5f2 50%, transparent);
  background: color-mix(in srgb, #5ea5f2 16%, transparent);
  color: #93c5fd;
}

html[data-theme='dark'] .ip-list-textarea__count--error,
html[data-theme='dark'] .ip-list-textarea__error-item {
  color: #fca5a5;
}

html[data-theme='dark'] .ip-list-textarea__errors {
  border-color: color-mix(in srgb, #f87171 45%, transparent);
  background: color-mix(in srgb, #dc2626 15%, transparent);
}
</style>

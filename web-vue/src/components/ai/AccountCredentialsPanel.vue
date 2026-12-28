<template>
  <div class="cred-panel space-y-2" data-testid="account-credentials-panel">
    <div
      v-for="item in credentialRows"
      :key="item.key"
      class="cred-row"
      :class="{ 'cred-row--empty': !item.configured }"
      :data-testid="`credential-row-${item.key}`"
    >
      <div class="cred-row__head">
        <div class="flex min-w-0 items-center gap-2">
          <span class="cred-row__label">{{ item.label }}</span>
          <code class="cred-row__field font-mono">{{ item.key }}</code>
          <span v-if="!item.configured" class="cred-row__badge cred-row__badge--empty">
            未配置
          </span>
          <span v-else-if="item.redacted" class="cred-row__badge cred-row__badge--warn">
            服务端已脱敏
          </span>
        </div>

        <div v-if="item.configured && !item.redacted" class="flex shrink-0 items-center gap-1.5">
          <Button
            type="button"
            size="xs"
            variant="outline"
            root-class="h-7 px-2 text-[11px] gap-1"
            :title="isRevealed(item.key) ? `隐藏 ${item.label} 明文` : `查看 ${item.label} 明文`"
            :aria-label="isRevealed(item.key) ? `隐藏 ${item.label} 明文` : `查看 ${item.label} 明文`"
            :aria-pressed="isRevealed(item.key)"
            :data-testid="`credential-toggle-${item.key}`"
            @click="toggleReveal(item.key)"
          >
            <!-- 闭眼：当前正在显示明文，点击隐藏 -->
            <svg
              v-if="isRevealed(item.key)"
              aria-hidden="true"
              viewBox="0 0 24 24"
              class="h-3.5 w-3.5 shrink-0"
              fill="none"
              stroke="currentColor"
              stroke-width="1.8"
              stroke-linecap="round"
              stroke-linejoin="round"
            >
              <path d="M17.94 17.94A10.07 10.07 0 0 1 12 20c-7 0-11-8-11-8a18.45 18.45 0 0 1 5.06-5.94" />
              <path d="M9.9 4.24A9.12 9.12 0 0 1 12 4c7 0 11 8 11 8a18.5 18.5 0 0 1-2.16 3.19" />
              <path d="M14.12 14.12a3 3 0 1 1-4.24-4.24" />
              <path d="M1 1l22 22" />
            </svg>
            <!-- 睁眼：当前打码隐藏，点击显示明文 -->
            <svg
              v-else
              aria-hidden="true"
              viewBox="0 0 24 24"
              class="h-3.5 w-3.5 shrink-0"
              fill="none"
              stroke="currentColor"
              stroke-width="1.8"
              stroke-linecap="round"
              stroke-linejoin="round"
            >
              <path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z" />
              <circle cx="12" cy="12" r="3" />
            </svg>
            <span>{{ isRevealed(item.key) ? '隐藏' : '查看' }}</span>
          </Button>

          <Button
            type="button"
            size="xs"
            variant="outline"
            root-class="h-7 px-2 text-[11px] gap-1"
            :title="`复制 ${item.label}`"
            :aria-label="`复制 ${item.label}`"
            :data-testid="`credential-copy-${item.key}`"
            @click="copyCredential(item)"
          >
            <svg
              aria-hidden="true"
              viewBox="0 0 24 24"
              class="h-3.5 w-3.5 shrink-0"
              fill="none"
              stroke="currentColor"
              stroke-width="1.8"
              stroke-linecap="round"
              stroke-linejoin="round"
            >
              <rect x="9" y="9" width="13" height="13" rx="2" />
              <path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" />
            </svg>
            <span>{{ copiedKey === item.key ? '已复制' : '复制' }}</span>
          </Button>
        </div>
      </div>

      <div
        v-if="item.configured && !item.redacted"
        class="cred-row__value font-mono"
        :class="isRevealed(item.key) ? 'cred-row__value--plain' : 'cred-row__value--masked'"
        :data-testid="`credential-value-${item.key}`"
      >
        {{ isRevealed(item.key) ? item.value : item.masked }}
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { Button } from 'nanocat-ui'
import type { Account } from '@/api/accounts'
import { useClipboard } from '@/composables/useClipboard'

type CredentialKey = 'access_token' | 'refresh_token' | 'cookie' | 'session_token'

type CredentialRow = {
  key: CredentialKey
  label: string
  value: string
  masked: string
  configured: boolean
  redacted: boolean
}

const props = defineProps<{
  account: Pick<Account, 'id' | 'backend_id' | 'access_token' | 'refresh_token' | 'cookie' | 'session_token'> | null
}>()

const { copy } = useClipboard()
const revealedMap = reactive<Record<CredentialKey, boolean>>({
  access_token: false,
  refresh_token: false,
  cookie: false,
  session_token: false,
})
const copiedKey = ref<CredentialKey | ''>('')
let copiedTimer: number | null = null

function cleanValue(raw: unknown): string {
  return String(raw ?? '').trim()
}

function isRedactedPlaceholder(value: string): boolean {
  const upper = value.toUpperCase()
  return upper === '[REDACTED]' || upper.includes('[REDACTED]')
}

/** 默认打码摘要：隐藏主体内容，保留极短首尾特征便于区分 */
function maskCredential(value: string): string {
  if (!value) return ''
  if (value.length <= 12) return '••••••••'
  return `${value.slice(0, 4)}••••••••${value.slice(-4)}`
}

const credentialRows = computed<CredentialRow[]>(() => {
  const acc = props.account
  const specs: Array<{ key: CredentialKey; label: string; raw: unknown }> = [
    { key: 'access_token', label: 'Access Token', raw: acc?.access_token },
    { key: 'refresh_token', label: 'Refresh Token', raw: acc?.refresh_token },
    { key: 'cookie', label: 'Cookie', raw: acc?.cookie },
    { key: 'session_token', label: 'Session Token', raw: acc?.session_token },
  ]
  return specs.map(({ key, label, raw }) => {
    const value = cleanValue(raw)
    const configured = value.length > 0
    const redacted = configured && isRedactedPlaceholder(value)
    return {
      key,
      label,
      value,
      masked: configured && !redacted ? maskCredential(value) : '',
      configured,
      redacted,
    }
  })
})

function resetRevealState() {
  revealedMap.access_token = false
  revealedMap.refresh_token = false
  revealedMap.cookie = false
  revealedMap.session_token = false
  copiedKey.value = ''
}

watch(
  () => `${props.account?.backend_id || ''}:${props.account?.id || ''}`,
  () => {
    resetRevealState()
  },
)

function isRevealed(key: CredentialKey): boolean {
  return Boolean(revealedMap[key])
}

function toggleReveal(key: CredentialKey) {
  revealedMap[key] = !revealedMap[key]
}

async function copyCredential(item: CredentialRow) {
  if (!item.configured || item.redacted || !item.value) return
  const ok = await copy(item.value, {
    success: `${item.label} 已复制`,
    error: `复制 ${item.label} 失败`,
  })
  if (!ok) return
  copiedKey.value = item.key
  if (copiedTimer !== null) {
    window.clearTimeout(copiedTimer)
  }
  copiedTimer = window.setTimeout(() => {
    if (copiedKey.value === item.key) {
      copiedKey.value = ''
    }
    copiedTimer = null
  }, 1500)
}

onBeforeUnmount(() => {
  if (copiedTimer !== null) {
    window.clearTimeout(copiedTimer)
    copiedTimer = null
  }
})
</script>

<style scoped>
.cred-row {
  padding: 0.6rem 0.75rem;
  border: 1px solid hsl(var(--border));
  border-radius: var(--radius);
  background: hsl(var(--muted) / 0.22);
}

.cred-row--empty {
  background: hsl(var(--muted) / 0.1);
  border-style: dashed;
}

.cred-row__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 0.5rem;
}

.cred-row__label {
  font-size: 0.75rem;
  font-weight: 600;
  color: hsl(var(--foreground));
}

.cred-row__field {
  font-size: 0.6875rem;
  color: hsl(var(--muted-foreground));
}

.cred-row__badge {
  display: inline-flex;
  align-items: center;
  padding: 0.08rem 0.4rem;
  border-radius: var(--radius);
  font-size: 0.6875rem;
  line-height: 1.3;
}

.cred-row__badge--empty {
  background: hsl(var(--muted) / 0.6);
  color: hsl(var(--muted-foreground));
}

.cred-row__badge--warn {
  background: hsl(var(--tone-warning-bg));
  color: hsl(var(--tone-warning-foreground));
}

.cred-row__value {
  margin-top: 0.45rem;
  padding: 0.45rem 0.6rem;
  border: 1px solid hsl(var(--border) / 0.8);
  border-radius: var(--radius);
  background: hsl(var(--card));
  font-size: 0.75rem;
  line-height: 1.45;
  color: hsl(var(--foreground));
}

.cred-row__value--masked {
  letter-spacing: 0.04em;
  color: hsl(var(--muted-foreground));
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.cred-row__value--plain {
  max-height: 7.5rem;
  overflow-y: auto;
  word-break: break-all;
  white-space: pre-wrap;
  user-select: all;
}
</style>

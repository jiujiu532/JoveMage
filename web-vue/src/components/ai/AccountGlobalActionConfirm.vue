<template>
  <ModalShell :open="open" max-width="28rem" :z-index="160" :close-on-backdrop="false">
    <ModalHeader
      :title="title"
      :bordered="false"
      compact
      @close="handleCancel"
    />
    <ModalBody density="compact" class="space-y-3">
      <div class="account-global-confirm__meta space-y-1.5 text-sm">
        <p>
          <span class="text-muted-foreground">渠道：</span>
          <span class="font-medium text-foreground">{{ channelLabel }}</span>
        </p>
        <p>
          <span class="text-muted-foreground">范围：</span>
          <span class="font-medium text-foreground">{{ scopeText }}</span>
        </p>
        <p v-if="scopeDetail" class="leading-relaxed text-muted-foreground">
          {{ scopeDetail }}
        </p>
        <p>
          <span class="text-muted-foreground">数量：</span>
          <span class="font-medium tabular-nums text-foreground">{{ count }}</span>
        </p>
        <p v-if="consequence" class="leading-relaxed text-muted-foreground">
          <span class="text-muted-foreground">后果：</span>{{ consequence }}
        </p>
      </div>

      <!-- 巡检：账号策略（按渠道，徽标只读 + 就地调整折叠） -->
      <div v-if="showPolicy" class="space-y-2 rounded-md border border-border px-3 py-2.5">
        <p class="text-xs font-medium text-foreground">账号策略（改动即生效，写入各渠道设置）</p>

        <template v-if="preview">
          <p class="text-xs text-muted-foreground">
            本次覆盖 {{ previewChannels.length }} 渠道 · 未覆盖渠道用全局默认
          </p>
          <div class="flex flex-wrap gap-1.5">
            <span
              v-for="ch in previewChannels"
              :key="ch.id"
              class="account-global-confirm__chip"
              :title="`${ch.name}：异常${policyStateLabel(ch.id, 'invalid')} · 耗尽${policyStateLabel(ch.id, 'exhausted')}`"
            >
              {{ ch.name }}
              <span class="account-global-confirm__chip-meta">
                异常{{ policyStateLabel(ch.id, 'invalid') }} · 耗尽{{ policyStateLabel(ch.id, 'exhausted') }}
              </span>
              <span v-if="!ch.probe_available" class="account-global-confirm__chip-tag">二期</span>
            </span>
          </div>

          <button
            v-if="previewChannels.length > 1"
            type="button"
            class="account-global-confirm__adjust-toggle"
            @click="adjustOpen = !adjustOpen"
          >
            {{ adjustOpen ? '▾ 收起调整' : '▸ 就地调整' }}
          </button>

          <div v-if="adjustOpen" class="space-y-2.5 border-t border-border pt-2">
            <div
              v-for="ch in previewChannels"
              :key="`adjust-${ch.id}`"
              class="space-y-1.5"
            >
              <p class="text-xs font-medium text-foreground">
                {{ ch.name }}
                <span v-if="!ch.probe_available" class="text-muted-foreground">（二期开放，本次不参与）</span>
              </p>
              <div class="grid grid-cols-1 gap-2 sm:grid-cols-2">
                <GroupedSelectMenu
                  :model-value="triStateOf(ch.id, 'invalid')"
                  :options="triStateOptions"
                  selected-indicator="none"
                  :aria-label="`${ch.name} 自动移除异常账号`"
                  block
                  @update:model-value="setPolicy(ch, 'invalid', String($event))"
                />
                <GroupedSelectMenu
                  :model-value="triStateOf(ch.id, 'exhausted')"
                  :options="triStateOptions"
                  selected-indicator="none"
                  :aria-label="`${ch.name} 自动移除额度耗尽账号`"
                  block
                  @update:model-value="setPolicy(ch, 'exhausted', String($event))"
                />
              </div>
            </div>
          </div>
          <p v-if="savedHint" class="text-xs text-emerald-600">{{ savedHint }}</p>
        </template>

        <!-- 预览未就绪降级：仅提示按渠道策略执行 -->
        <p v-else class="text-xs text-muted-foreground">
          按各渠道「账号策略」执行（异常/额度耗尽是否自动删除，以设置页为准）。
        </p>
      </div>

      <!-- 巡检：后果预估（不调上游，按本地状态+策略估算） -->
      <div
        v-if="showPolicy && preview && (preview.estimated_delete > 0 || preview.estimated_mark > 0)"
        class="space-y-1 rounded-md border border-amber-500/40 bg-amber-500/5 px-3 py-2.5 text-xs"
      >
        <p class="font-medium text-foreground">⚠ 本次预计（以探活结果为准）：</p>
        <p v-if="preview.estimated_delete > 0" class="text-rose-600">
          自动删除 {{ preview.estimated_delete }} 个账号{{ deleteBreakdown }}
        </p>
        <p v-if="preview.estimated_mark > 0" class="text-amber-600">
          仅标记不删 {{ preview.estimated_mark }} 个（改状态保留账号）
        </p>
        <p v-if="preview.estimated_ok > 0" class="text-muted-foreground">
          正常 {{ preview.estimated_ok }} 个
        </p>
      </div>

      <div v-if="requireTypedConfirm" class="space-y-1.5">
        <p class="text-xs font-medium text-rose-600">
          ⚠ 高危操作：请输入 DELETE 以确认
        </p>
        <Input
          :model-value="typedConfirm"
          block
          placeholder="DELETE"
          autocomplete="off"
          @update:model-value="typedConfirm = String($event || '').trim()"
        />
      </div>

      <div v-if="muteOptions.length" class="space-y-1.5">
        <p class="text-xs font-medium text-muted-foreground">提醒设置</p>
        <label
          v-for="option in muteOptions"
          :key="option.value"
          class="flex cursor-pointer items-center gap-2 text-xs text-foreground"
        >
          <input
            v-model="muteMode"
            type="radio"
            class="account-global-confirm__radio"
            :value="option.value"
            name="account-global-confirm-mute"
          >
          <span>{{ option.label }}</span>
        </label>
      </div>
    </ModalBody>
    <ModalFooter compact>
      <Button size="sm" variant="outline" @click="handleCancel">
        {{ cancelText }}
      </Button>
      <Button
        size="sm"
        :variant="danger ? 'primary' : 'primary'"
        :root-class="danger ? 'account-global-confirm__danger-btn' : ''"
        :disabled="!canConfirm"
        @click="handleConfirm"
      >
        {{ confirmText }}
      </Button>
    </ModalFooter>
  </ModalShell>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Button, Input } from 'nanocat-ui'
import ModalBody from './ModalBody.vue'
import ModalFooter from './ModalFooter.vue'
import ModalHeader from './ModalHeader.vue'
import ModalShell from './ModalShell.vue'
import GroupedSelectMenu from '@/components/ui/GroupedSelectMenu.vue'
import { accountsApi, type AccountInspectPreview, type AccountInspectPreviewChannel } from '@/api/accounts'
import { useSettingsStore } from '@/stores/settings'
import type { ConfirmMuteMode } from '@/views/accounts/accountConfirmMute'

/** 巡检预览请求参数（由调用方按 scope 给出） */
export type InspectPreviewParams = {
  scope: 'filter' | 'channel' | 'all'
  keyword?: string
  status?: string
  group_id?: string
  source_type?: string
}

const props = withDefaults(defineProps<{
  open: boolean
  title?: string
  channelLabel?: string
  scopeText?: string
  /** 范围补充说明（如「当前筛选」具体条件、「当前渠道」具体渠道） */
  scopeDetail?: string
  count?: number
  consequence?: string
  policyLines?: string[]
  requireTypedConfirm?: boolean
  danger?: boolean
  confirmText?: string
  cancelText?: string
  /** 可选的提醒降频档；空数组表示不展示 */
  muteOptions?: Array<{ value: ConfirmMuteMode; label: string }>
  /** 巡检策略区（按渠道）：是否展示 */
  showPolicy?: boolean
  /** 巡检预览请求参数；提供则在打开时拉取预估 */
  inspectParams?: InspectPreviewParams | null
  /** 兼容旧字段（不再使用，策略已改按渠道） */
  policyInvalid?: boolean
  policyLimited?: boolean
}>(), {
  title: '确认操作',
  channelLabel: '当前渠道',
  scopeText: '',
  scopeDetail: '',
  count: 0,
  consequence: '',
  policyLines: () => [],
  requireTypedConfirm: false,
  danger: false,
  confirmText: '确认',
  cancelText: '取消',
  muteOptions: () => [],
  showPolicy: false,
  inspectParams: null,
  policyInvalid: false,
  policyLimited: false,
})

const emit = defineEmits<{
  (e: 'confirm', payload: { muteMode: ConfirmMuteMode; policyInvalid: boolean; policyLimited: boolean }): void
  (e: 'cancel'): void
}>()

const settingsStore = useSettingsStore()

const typedConfirm = ref('')
const muteMode = ref<ConfirmMuteMode>('always')

// ── 巡检预览与按渠道策略 ─────────────────────────────
const preview = ref<AccountInspectPreview | null>(null)
const adjustOpen = ref(false)
const savedHint = ref('')
/** 本地编辑中的策略覆盖：channelId -> { invalid?: bool|null, exhausted?: bool|null } */
const editState = ref<Record<string, { invalid?: boolean | null; exhausted?: boolean | null }>>({})

const triStateOptions = [
  { label: '跟随全局', value: 'follow' },
  { label: '开启', value: 'on' },
  { label: '关闭', value: 'off' },
]

const previewChannels = computed<AccountInspectPreviewChannel[]>(() => preview.value?.channels || [])

async function loadPreview() {
  if (!props.showPolicy || !props.inspectParams) {
    preview.value = null
    return
  }
  try {
    const result = await accountsApi.inspectPreview({
      scope: props.inspectParams.scope,
      keyword: props.inspectParams.keyword ?? '',
      status: (props.inspectParams.status as 'all' | 'normal' | 'limited' | 'abnormal' | 'disabled') ?? 'all',
      group_id: props.inspectParams.group_id ?? 'all',
      source_type: props.inspectParams.source_type ?? 'all',
    })
    preview.value = result
    // 初始化编辑态：source=channel 用渠道值，global 视为跟随(null)
    const state: Record<string, { invalid?: boolean | null; exhausted?: boolean | null }> = {}
    for (const ch of result.channels) {
      state[ch.id] = {
        invalid: ch.auto_remove_invalid_source === 'channel' ? ch.auto_remove_invalid : null,
        exhausted: ch.auto_remove_exhausted_source === 'channel' ? ch.auto_remove_exhausted : null,
      }
    }
    editState.value = state
    // 单渠道默认展开编辑，混合折叠
    adjustOpen.value = result.channels.length === 1
  } catch {
    // 接口未就绪/失败：降级，不展示预估与徽标
    preview.value = null
  }
}

/** 三态取值：优先本地编辑态，否则预览里的渠道覆盖值 */
function triStateOf(channelId: string, kind: 'invalid' | 'exhausted'): string {
  const local = editState.value[channelId]?.[kind]
  const value = local === undefined ? null : local
  if (value === true) return 'on'
  if (value === false) return 'off'
  return 'follow'
}

function policyStateLabel(channelId: string, kind: 'invalid' | 'exhausted'): string {
  const ch = previewChannels.value.find((item) => item.id === channelId)
  const local = editState.value[channelId]?.[kind]
  // 有本地覆盖：on/off；无：看预览来源
  if (local === true) return '开'
  if (local === false) return '关'
  if (local === null) return '跟随'
  if (!ch) return '跟随'
  const source = kind === 'invalid' ? ch.auto_remove_invalid_source : ch.auto_remove_exhausted_source
  const value = kind === 'invalid' ? ch.auto_remove_invalid : ch.auto_remove_exhausted
  return source === 'channel' ? (value ? '开' : '关') : '跟随'
}

async function setPolicy(ch: AccountInspectPreviewChannel, kind: 'invalid' | 'exhausted', mode: string) {
  const value: boolean | null = mode === 'on' ? true : mode === 'off' ? false : null
  const current = editState.value[ch.id] || {}
  editState.value = { ...editState.value, [ch.id]: { ...current, [kind]: value } }

  // 立即写盘到 channels.<id>
  const key = kind === 'invalid' ? 'auto_remove_invalid' : 'auto_remove_exhausted'
  try {
    const existing = settingsStore.settings?.channels?.[ch.id] || {}
    await settingsStore.updateSettingsPatch({
      channels: {
        [ch.id]: {
          ...existing,
          [key]: value,
        },
      },
    })
    savedHint.value = `已保存到 ${ch.name} 渠道设置`
    window.setTimeout(() => { savedHint.value = '' }, 2000)
  } catch {
    savedHint.value = '保存失败，请重试'
  }
}

const deleteBreakdown = computed(() => {
  if (!preview.value) return ''
  const names = preview.value.channels
    .filter((ch) => ch.estimated_delete > 0)
    .map((ch) => ch.name)
  return names.length ? `（${names.join('、')}）` : ''
})

watch(() => props.open, (open) => {
  if (open) {
    typedConfirm.value = ''
    muteMode.value = 'always'
    savedHint.value = ''
    void loadPreview()
  }
})

const canConfirm = computed(() => {
  if (!props.requireTypedConfirm) return true
  return typedConfirm.value === 'DELETE'
})

function handleConfirm() {
  if (!canConfirm.value) return
  // 策略已在编辑时写盘，confirm 不再携带策略（保留字段以兼容旧调用）
  emit('confirm', { muteMode: muteMode.value, policyInvalid: false, policyLimited: false })
}

function handleCancel() {
  emit('cancel')
}
</script>

<style scoped>
.account-global-confirm__radio {
  accent-color: hsl(var(--primary));
}

.account-global-confirm__chip {
  display: inline-flex;
  align-items: center;
  gap: 0.4rem;
  padding: 0.15rem 0.5rem;
  font-size: 11px;
  font-weight: 600;
  border: 1.5px solid var(--bauhaus-ink, #2d2d2d);
  border-radius: var(--radius);
  background: hsl(var(--card));
  color: hsl(var(--foreground));
}

.account-global-confirm__chip-meta {
  font-weight: 500;
  color: hsl(var(--muted-foreground));
}

.account-global-confirm__chip-tag {
  padding: 0 0.3rem;
  font-size: 10px;
  border-radius: 999px;
  border: 1px solid var(--bauhaus-line-soft, hsl(var(--border)));
  background: hsl(var(--muted));
  color: hsl(var(--muted-foreground));
}

.account-global-confirm__adjust-toggle {
  font-size: 11px;
  font-weight: 600;
  color: hsl(var(--primary));
  cursor: pointer;
}

.account-global-confirm__adjust-toggle:hover {
  text-decoration: underline;
}

.account-global-confirm__danger-btn {
  border-color: hsl(var(--destructive) / 0.55) !important;
  background: hsl(var(--destructive)) !important;
  color: hsl(var(--destructive-foreground, 0 0% 100%)) !important;
}

.account-global-confirm__danger-btn:disabled {
  opacity: 0.55;
}
</style>

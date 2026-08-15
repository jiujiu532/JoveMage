<template>
  <div class="settings-check-grid settings-check-grid--single">
    <!-- 全部渠道：勾选 = 不限渠道（值=null，新渠道自动可用） -->
    <div class="settings-check-item">
      <div class="settings-check-control">
        <Checkbox
          :model-value="isAll"
          :disabled="disabled"
          @update:model-value="toggleAll"
        >
          全部渠道
        </Checkbox>
        <HelpTip text="不限制可用渠道；后续新增的渠道对该密钥自动可用。取消勾选可改为仅允许下方勾选的渠道。" />
      </div>
    </div>

    <!-- 全部态：纯展示已包含的渠道（无可点框，避免「漏勾」错觉） -->
    <div v-if="isAll" class="channel-multi-select__all-list">
      <span class="channel-multi-select__all-hint">已包含全部渠道：</span>
      <ChannelBadge
        v-for="channel in channels"
        :key="channel.id"
        :channel="channel.id"
        :show-dot="false"
        size="xs"
        force
      />
    </div>

    <!-- 白名单态：逐渠道勾选 -->
    <template v-else>
      <div v-for="channel in channels" :key="channel.id" class="settings-check-item">
        <div class="settings-check-control">
          <Checkbox
            :model-value="selectedSet.has(channel.id)"
            :disabled="disabled"
            @update:model-value="(checked: boolean) => toggleChannel(channel.id, checked)"
          >
            <span class="channel-multi-select__label">
              <ChannelBadge :channel="channel.id" :show-dot="false" size="xs" force />
            </span>
          </Checkbox>
        </div>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { Checkbox, HelpTip } from 'nanocat-ui'
import ChannelBadge from '@/components/ai/ChannelBadge.vue'
import { listChannels } from '@/config/channels'

/**
 * 密钥渠道白名单选择器（受控组件，无内部状态副本）。
 * 值语义：null = 全部渠道；string[] = 白名单（可少于全集）。
 * 渠道列表读注册表（含未启用，便于提前授权），新增渠道自动出现。
 *
 * 交互约定：
 * - 勾「全部」→ 值=null，渠道以徽标纯展示（无复选框，杜绝「勾全部却像漏勾」）。
 * - 取消「全部」→ 进入白名单态，子渠道全不勾，由用户逐个勾选。
 * - 「全部」仅由该复选框控制；子渠道逐个勾选不做自动归一，避免竞态抖动。
 * - 注意：空数组 [] 在后端会被归一为「全部」，故白名单态至少勾一个才有意义（由弹窗层拦截空提交）。
 */
const props = defineProps<{
  modelValue: string[] | null
  disabled?: boolean
}>()

const emit = defineEmits<{
  (e: 'update:modelValue', value: string[] | null): void
}>()

const channels = computed(() => listChannels())
const selectedSet = computed(() => new Set(props.modelValue ?? []))
// 全部态仅由「全部渠道」复选框控制（值=null）。子渠道逐个勾选不做自动归一，避免竞态抖动。
const isAll = computed(() => props.modelValue === null)

function toggleAll(checked: boolean) {
  // 勾「全部」→ null；取消「全部」→ 白名单态，子渠道全不勾，由用户逐个勾选
  emit('update:modelValue', checked ? null : [])
}

function toggleChannel(channelId: string, checked: boolean) {
  const next = new Set(selectedSet.value)
  if (checked) {
    next.add(channelId)
  } else {
    next.delete(channelId)
  }
  emit('update:modelValue', Array.from(next))
}
</script>

<style scoped>
.channel-multi-select__label {
  display: inline-flex;
  align-items: center;
}

.channel-multi-select__all-list {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  padding: 8px 12px;
  border-radius: 6px;
  background: hsl(var(--muted) / 0.35);
}

.channel-multi-select__all-hint {
  font-size: 12px;
  color: hsl(var(--muted-foreground));
}
</style>

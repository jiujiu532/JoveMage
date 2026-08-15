<template>
  <div class="settings-check-grid settings-check-grid--single">
    <!-- 全部渠道：勾选 = null（不限渠道，新渠道自动可用） -->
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
 * 值语义：null = 全部渠道；string[] = 白名单。
 * 渠道列表读注册表（含未启用，便于提前授权），新增渠道自动出现。
 *
 * 交互：勾「全部」→ 渠道以徽标纯展示（不出现可点复选框，杜绝「勾了全部却像漏勾」）；
 * 取消「全部」→ 进入白名单态，逐渠道勾选。
 */
const props = defineProps<{
  modelValue: string[] | null
  disabled?: boolean
}>()

const emit = defineEmits<{
  (e: 'update:modelValue', value: string[] | null): void
}>()

const channels = computed(() => listChannels())
const isAll = computed(() => props.modelValue === null)
const selectedSet = computed(() => new Set(props.modelValue ?? []))

function toggleAll(checked: boolean) {
  // 勾「全部」→ null；取消「全部」→ 进入白名单态，默认全选让用户再做减法
  emit('update:modelValue', checked ? null : channels.value.map((c) => c.id))
}

function toggleChannel(channelId: string, checked: boolean) {
  const next = new Set(selectedSet.value)
  if (checked) {
    next.add(channelId)
  } else {
    next.delete(channelId)
  }
  // 全选/全不选都回到「全部」(null)，避免空白名单锁死
  if (next.size === 0 || next.size === channels.value.length) {
    emit('update:modelValue', null)
    return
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

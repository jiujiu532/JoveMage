<template>
  <div class="settings-check-grid settings-check-grid--single">
    <!-- 全部保留渠道：勾选 = 不限渠道（值=null） -->
    <div class="settings-check-item">
      <div class="settings-check-control">
        <Checkbox
          :model-value="isAll"
          :disabled="disabled"
          @update:model-value="toggleAll"
        >
          全部保留渠道
        </Checkbox>
        <HelpTip text="允许该 API 密钥调用全部已启用的保留渠道（ChatGPT / Vivify / igly）。取消勾选可指定允许调用的渠道子集。" />
      </div>
    </div>

    <!-- 全部态：纯展示已包含的保留渠道 -->
    <div v-if="isAll" class="channel-multi-select__all-list">
      <span class="channel-multi-select__all-hint">已授权全部保留渠道：</span>
      <ChannelBadge
        v-for="channel in channels"
        :key="channel.id"
        :channel="channel.id"
        :show-dot="false"
        size="xs"
        force
      />
    </div>

    <!-- 白名单子集态：逐渠道勾选 -->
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
 * API 密钥渠道范围选择器（受控组件）。
 * 值语义：
 * - null = 全部保留渠道
 * - string[] = 指定渠道白名单子集（若为 [] 表示 0 个可用渠道受限态）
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
const isAll = computed(() => props.modelValue === null)

function toggleAll(checked: boolean) {
  emit('update:modelValue', checked ? null : channels.value.map((ch) => ch.id))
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

<template>
  <div class="flex flex-wrap items-center gap-1.5" :class="alignClass">
    <Button
      v-if="showClearCooldown"
      size="xs"
      variant="outline"
      root-class="shrink-0 whitespace-nowrap border-amber-500/50 text-amber-700 dark:text-amber-300"
      :disabled="item.is_demo || clearingCooldown"
      @click="emit('clear-cooldown')"
    >
      {{ clearingCooldown ? '解除中...' : '解除冷却' }}
    </Button>
    <Button
      size="xs"
      variant="outline"
      root-class="w-14 justify-center"
      :disabled="item.is_demo"
      @click="emit('edit')"
    >
      编辑
    </Button>
    <FloatingActionMenu
      label="更多"
      :items="menuItems"
      :disabled="item.is_demo"
      align="right"
      size="sm"
      trigger-class="h-7 justify-center px-2 text-[11px]"
      :trigger-width="64"
      @select="handleSelect"
    />
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { Button } from 'nanocat-ui'
import type { ActionMenuItem } from 'nanocat-ui'
import type { Account } from '@/api/accounts'
import { hasAccountCooldown } from '@/views/accounts/viewUtils'
import FloatingActionMenu from './FloatingActionMenu.vue'
import { actionMenuGroups } from './menuItems'

const props = withDefaults(defineProps<{
  item: Account
  refreshing?: boolean
  resetting?: boolean
  clearingCooldown?: boolean
  align?: 'start' | 'end'
}>(), {
  refreshing: false,
  resetting: false,
  clearingCooldown: false,
  align: 'start',
})

const emit = defineEmits<{
  (e: 'edit'): void
  (e: 'toggle-enabled'): void
  (e: 'refresh-token'): void
  (e: 'reset-state'): void
  (e: 'clear-cooldown'): void
  (e: 'remove'): void
}>()

const showClearCooldown = computed(() => hasAccountCooldown(props.item))

const alignClass = computed(() => (
  props.align === 'end' ? 'justify-end' : 'justify-start'
))

const menuItems = computed<ActionMenuItem[]>(() => actionMenuGroups(
  [
    {
      key: 'refresh-token',
      label: props.refreshing ? '续期刷新中...' : '刷新授权凭据',
      disabled: props.refreshing,
    },
    ...(showClearCooldown.value
      ? [{
          key: 'clear-cooldown',
          label: props.clearingCooldown ? '解除冷却中...' : '解除冷却',
          disabled: props.clearingCooldown,
        }]
      : []),
    {
      key: 'reset-state',
      label: props.resetting ? '重置中...' : '重置状态',
      disabled: props.resetting,
    },
  ],
  [
    {
      key: 'toggle-enabled',
      label: props.item.enabled ? '禁用账号' : '启用账号',
    },
  ],
  [
    {
      key: 'remove',
      label: '删除账号',
      danger: true,
    },
  ],
))

function handleSelect(key: string) {
  if (key === 'toggle-enabled') emit('toggle-enabled')
  if (key === 'refresh-token') emit('refresh-token')
  if (key === 'clear-cooldown') emit('clear-cooldown')
  if (key === 'reset-state') emit('reset-state')
  if (key === 'remove') emit('remove')
}
</script>

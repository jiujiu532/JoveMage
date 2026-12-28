<template>
  <div class="space-y-6">
    <SettingsUserKeysPanel />
  </div>
</template>

<script setup lang="ts">
import { onMounted } from 'vue'
import { useChannels } from '@/composables/useChannels'
import SettingsUserKeysPanel from '@/views/settings/SettingsUserKeysPanel.vue'

const { loadChannels } = useChannels()

onMounted(() => {
  void loadChannels()
})
</script>

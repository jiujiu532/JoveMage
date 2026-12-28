import { computed, ref } from 'vue'
import { channelsApi } from '@/api/channels'
import {
  enabledHasCapability,
  listBypassChannels,
  listChannels,
  listEnabledBypassChannels,
  listEnabledChannels,
  setChannelsFromApi,
  unionEnabledCapabilities,
  useChannelRegistry,
  type ChannelCapability,
  type ChannelDescriptor,
} from '@/config/channels'

/**
 * 渠道数据接入：拉 GET /api/channels → setChannelsFromApi。
 * 失败保持本地 DEFAULT_CHANNELS，页面不空。
 */

const isLoading = ref(false)
const loadError = ref('')
const hasLoadedOnce = ref(false)
let inflight: Promise<ChannelDescriptor[]> | null = null
let requestSeq = 0

export function useChannels() {
  const registry = useChannelRegistry()

  const channels = computed(() => registry.value)
  const enabledChannels = computed(() => listEnabledChannels())
  const bypassChannels = computed(() => listBypassChannels())
  const enabledBypassChannels = computed(() => listEnabledBypassChannels())

  const enabledCapabilities = computed<ChannelCapability[]>(() => {
    void registry.value
    return unionEnabledCapabilities()
  })

  const canImage = computed(() => {
    void registry.value
    return enabledHasCapability('image')
  })

  const canEdit = computed(() => {
    void registry.value
    return enabledHasCapability('edit')
  })

  async function loadChannels(force = false): Promise<ChannelDescriptor[]> {
    if (!force) {
      if (inflight) return inflight
      if (hasLoadedOnce.value) return listChannels()
    }

    // force=true 时不复用旧 inflight，发起新请求并按递增序号拦截乱序旧响应
    const seq = ++requestSeq
    isLoading.value = true
    loadError.value = ''

    const request = (async () => {
      try {
        const response = await channelsApi.list()
        if (seq !== requestSeq) {
          return inflight ?? listChannels()
        }
        const next = setChannelsFromApi(response?.channels)
        hasLoadedOnce.value = true
        return next
      } catch (error: unknown) {
        if (seq !== requestSeq) {
          return inflight ?? listChannels()
        }
        const message = error instanceof Error ? error.message : '加载渠道列表失败'
        loadError.value = message
        // 请求失败时不锁死 hasLoadedOnce，允许切页或重试重新拉取
        return listChannels()
      } finally {
        if (seq === requestSeq) {
          isLoading.value = false
          inflight = null
        }
      }
    })()

    inflight = request
    return request
  }

  return {
    channels,
    enabledChannels,
    bypassChannels,
    enabledBypassChannels,
    enabledCapabilities,
    canImage,
    canEdit,
    isLoading,
    loadError,
    hasLoadedOnce,
    loadChannels,
  }
}

import type { Settings } from '@/types/api'
import {
  UNKNOWN_CHANNEL_ID,
  channelOfModel,
  getChannel,
  listChannels,
} from '@/config/channels'

export const FALLBACK_CHATGPT_IMAGE_MODELS = [
  'gpt-image-2.6',
] as const

export const FALLBACK_VIVIFY_IMAGE_MODELS = [
  'vivify-gpt-image-2',
  'vivify-gpt-image-2.5-flare',
  'vivify-gpt-image-2.5-sunburst',
  'vivify-gpt-image-1.5',
  'vivify-nano-banana-pro',
  'vivify-nano-banana-2',
  'vivify-wan-2.7-image',
  'vivify-flux-2',
] as const

export const FALLBACK_IGLY_IMAGE_MODELS = [
  'igly-flash',
  'igly-nano-banana-2-lite',
  'igly-pro',
  'igly-nano-banana-2',
  'igly-gpt-image-2.5',
  'igly-gpt-image-2',
  'igly-seedream-5-lite',
  'igly-seedream-5-pro',
] as const

export const FALLBACK_IMAGE_MODELS = [
  ...FALLBACK_CHATGPT_IMAGE_MODELS,
]

export const FALLBACK_IMAGE_MODELS_BY_CHANNEL: Readonly<Record<string, readonly string[]>> = {
  chatgpt: FALLBACK_CHATGPT_IMAGE_MODELS,
  vivify: FALLBACK_VIVIFY_IMAGE_MODELS,
  igly: FALLBACK_IGLY_IMAGE_MODELS,
}

function normalizeList(raw: unknown): string[] {
  if (!Array.isArray(raw)) return []
  const result: string[] = []
  for (const item of raw) {
    const value = String(item || '').trim()
    if (!value || result.includes(value)) continue
    result.push(value)
  }
  return result
}

function resolveConfiguredChatGptModel(settings?: Settings | null): string {
  const candidate = String(settings?.image_model_name || '').trim()
  if (!candidate) return ''
  return channelOfModel(candidate, candidate) === 'chatgpt' ? candidate : ''
}

export function isChannelImageModel(
  model: string,
  channelId?: string,
  chatGptImageModelName?: string,
): boolean {
  const resolved = channelOfModel(model, chatGptImageModelName)
  if (resolved === UNKNOWN_CHANNEL_ID) return false
  if (channelId) {
    return resolved === String(channelId).trim().toLowerCase()
  }
  return true
}

export function isVivifyImageModel(model: string): boolean {
  return isChannelImageModel(model, 'vivify')
}

export function isIglyImageModel(model: string): boolean {
  return isChannelImageModel(model, 'igly')
}

export function isImageModelId(model: string, chatGptImageModelName?: string): boolean {
  return channelOfModel(model, chatGptImageModelName) !== UNKNOWN_CHANNEL_ID
}

export function ensureChannelImageModels(
  models: string[],
  channelId: string,
  settings?: Settings | null,
): string[] {
  const configuredChatGptModel = resolveConfiguredChatGptModel(settings)
  const base = normalizeList(models).filter((model) => isImageModelId(model, configuredChatGptModel))

  // 当已配置 ChatGPT 对外模型名时，优先覆盖 ChatGPT 的离线兜底/历史残留模型
  if (channelId === 'chatgpt' && configuredChatGptModel) {
    const nonChatGptModels = base.filter(
      (model) => channelOfModel(model, configuredChatGptModel) !== 'chatgpt',
    )
    return normalizeList([configuredChatGptModel, ...nonChatGptModels])
  }

  const hasChannelModel = base.some((model) => (
    isChannelImageModel(model, channelId, configuredChatGptModel)
  ))
  if (hasChannelModel) return base

  const extras: string[] = []
  if (channelId === 'vivify' && settings?.vivify_default_model) {
    const defaultModel = String(settings.vivify_default_model).trim()
    if (defaultModel && isChannelImageModel(defaultModel, 'vivify', configuredChatGptModel)) {
      extras.push(defaultModel)
    }
  }
  if (channelId === 'igly') {
    const iglyDefault = String(settings?.channels?.igly?.default_model || '').trim()
    if (iglyDefault && isChannelImageModel(iglyDefault, 'igly', configuredChatGptModel)) {
      extras.push(iglyDefault)
    }
  }
  const descriptorModels = getChannel(channelId)?.image_models || []
  extras.push(...descriptorModels, ...(FALLBACK_IMAGE_MODELS_BY_CHANNEL[channelId] || []))
  return normalizeList([...base, ...extras])
}

export function resolveImageModels(settings: Settings | null | undefined): string[] {
  const configuredChatGptModel = resolveConfiguredChatGptModel(settings)
  const isKnownModel = (model: string) => isImageModelId(model, configuredChatGptModel)
  const fromImageConfig = normalizeList(settings?.image_generation?.model_options).filter(isKnownModel)
  const fromCatalog = normalizeList(settings?.model_catalog?.image_api_models).filter(isKnownModel)

  let base: string[]
  if (fromImageConfig.length > 0) {
    base = fromImageConfig
  } else if (fromCatalog.length > 0) {
    base = fromCatalog
  } else if (configuredChatGptModel) {
    base = [configuredChatGptModel]
  } else {
    base = [...FALLBACK_CHATGPT_IMAGE_MODELS]
  }

  // settings.image_model_name 非空时优先替换历史残留/离线兜底的 ChatGPT 模型，避免被旧配置遮蔽
  if (configuredChatGptModel) {
    const nonChatGptModels = base.filter(
      (model) => channelOfModel(model, configuredChatGptModel) !== 'chatgpt',
    )
    base = [configuredChatGptModel, ...nonChatGptModels]
  }

  let result = normalizeList(base)
  for (const channel of listChannels()) {
    if (!channel.enabled || !channel.capabilities.includes('image')) continue
    result = ensureChannelImageModels(result, channel.id, settings)
  }
  return result
}

export function groupImageModelsByChannel(
  models: readonly string[],
  chatGptImageModelName?: string,
): Record<string, string[]> {
  const grouped: Record<string, string[]> = {
    chatgpt: [],
    vivify: [],
    igly: [],
  }
  for (const rawModel of models) {
    const model = String(rawModel || '').trim()
    if (!model) continue
    const cid = channelOfModel(model, chatGptImageModelName)
    if (cid === UNKNOWN_CHANNEL_ID) continue
    if (!grouped[cid]) grouped[cid] = []
    if (!grouped[cid].includes(model)) {
      grouped[cid].push(model)
    }
  }
  return grouped
}

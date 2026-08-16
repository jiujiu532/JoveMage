import type { Settings } from '@/types/api'
import { channelOfModel, getChannel, isDefaultChannel, listChannels } from '@/config/channels'

export const FALLBACK_CHAT_MODELS = [
  'auto',
  'gpt-5',
  'gpt-5-1',
  'gpt-5-2',
  'gpt-5-3',
  'gpt-5-3-mini',
  'gpt-5-5',
  'gpt-5-mini',
]

export const FALLBACK_IMAGE_MODELS = [
  'gpt-image-2',
]

/**
 * Firefly 图像族级 id 兜底（对齐 services/backends/firefly_catalog 与设置页建议列表）。
 * 后端 /api/model-catalog 目前不注入 Firefly 图像；画图下拉靠此补齐。
 * 渠道未启用时由 groupImageModelsByChannel 隐藏整组。
 */
export const FALLBACK_FIREFLY_IMAGE_MODELS = [
  'firefly-nano-banana-pro',
  'firefly-nano-banana',
  'firefly-nano-banana2',
  'firefly-gpt-image-2',
  'firefly-gpt-image-1.5',
]

/** Vivify 图像族级 id 兜底（对齐 services/backends/vivify_catalog） */
export const FALLBACK_VIVIFY_IMAGE_MODELS = [
  'vivify-gpt-image-2',
]

/** GPT Image 2 图像族级 id 兜底（对齐 services/backends/gptimage2_catalog） */
export const FALLBACK_GPTIMAGE2_IMAGE_MODELS = [
  'gptimage2-gpt-image-2',
  'gptimage2-gpt-image-2-thinking',
  'gptimage2-gpt-image-2-4k',
]

/** 按渠道的图像族级兜底表：新增渠道在 DEFAULT_CHANNELS 注册 + 在此登记兜底模型即可自动补齐 */
export const FALLBACK_IMAGE_MODELS_BY_CHANNEL: Readonly<Record<string, readonly string[]>> = {
  firefly: FALLBACK_FIREFLY_IMAGE_MODELS,
  vivify: FALLBACK_VIVIFY_IMAGE_MODELS,
  gptimage2: FALLBACK_GPTIMAGE2_IMAGE_MODELS,
}

/** settings 中渠道专属「默认模型」字段名（无则渠道没有默认模型概念） */
const DEFAULT_MODEL_KEY_BY_CHANNEL: Readonly<Record<string, string>> = {
  firefly: 'firefly_default_model',
  vivify: 'vivify_default_model',
}

/** 无 catalog 时的视频模型兜底（Firefly 族级 id） */
export const FALLBACK_VIDEO_MODELS = [
  'firefly-sora2',
  'firefly-veo31',
  'firefly-kling3',
]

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

/** 取出 `{channel}-` / `{channel}_` 后的 rest；裸 id 返回 ''；非该渠道返回 null */
function channelModelRest(model: string, channelId: string): string | null {
  const value = String(model || '').trim().toLowerCase()
  const id = String(channelId || '').trim().toLowerCase()
  if (!value || !id) return null
  if (value === id) return ''
  if (value.startsWith(`${id}-`)) return value.slice(id.length + 1)
  if (value.startsWith(`${id}_`)) return value.slice(id.length + 1)
  return null
}

/**
 * 族标记匹配：等值 / 连字符 / 点号，以及族名后直接接数字（nano-banana2）。
 * 禁止把 nano-bananapro 这种无分隔拼写误判为 nano-banana 族。
 */
function matchesFamilyMarker(rest: string, marker: string): boolean {
  if (rest === marker) return true
  if (rest.startsWith(`${marker}-`) || rest.startsWith(`${marker}.`)) return true
  if (!rest.startsWith(marker)) return false
  const next = rest.charAt(marker.length)
  return !next || !/[a-z]/i.test(next)
}

function channelFamilies(channelId: string, kind: 'image' | 'video'): string[] {
  const descriptor = getChannel(channelId)
  const raw = kind === 'image' ? descriptor?.image_families : descriptor?.video_families
  if (!Array.isArray(raw)) return []
  const result: string[] = []
  for (const item of raw) {
    const value = String(item || '').trim().toLowerCase()
    if (!value || result.includes(value)) continue
    result.push(value)
  }
  return result
}

function matchesVideoFamily(rest: string, marker: string): boolean {
  return rest === marker || rest.startsWith(marker)
}

/**
 * 渠道图像模型：读档案 image_families / video_families。
 * 有视频族 → 仅图像族命中算图像（Firefly）；无视频族 → 整组前缀算图像（Vivify）。
 * 图像族优先于视频族，保证互斥。
 */
export function isChannelImageModel(model: string, channelId?: string): boolean {
  const id = String(channelId || channelOfModel(model) || '').trim().toLowerCase()
  if (!id || isDefaultChannel(id)) return false
  const rest = channelModelRest(model, id)
  if (rest === null) return false
  const imageFamilies = channelFamilies(id, 'image')
  const videoFamilies = channelFamilies(id, 'video')
  if (rest === '') return videoFamilies.length === 0
  if (imageFamilies.some((marker) => matchesFamilyMarker(rest, marker))) return true
  if (videoFamilies.some((marker) => matchesVideoFamily(rest, marker))) return false
  return videoFamilies.length === 0
}

/** 渠道视频模型：视频族命中且未命中图像族 */
export function isChannelVideoModel(model: string, channelId?: string): boolean {
  const id = String(channelId || channelOfModel(model) || '').trim().toLowerCase()
  if (!id || isDefaultChannel(id)) return false
  const rest = channelModelRest(model, id)
  if (rest === null || !rest) return false
  const imageFamilies = channelFamilies(id, 'image')
  const videoFamilies = channelFamilies(id, 'video')
  if (imageFamilies.some((marker) => matchesFamilyMarker(rest, marker))) return false
  return videoFamilies.some((marker) => matchesVideoFamily(rest, marker))
}

/** Firefly 图像模型：nano-banana / gpt-image 族（档案 image_families） */
export function isFireflyImageModel(model: string): boolean {
  return isChannelImageModel(model, 'firefly')
}

/** Firefly 视频模型：sora2 / veo31 / kling 族（与图像族互斥） */
export function isFireflyVideoModel(model: string): boolean {
  return isChannelVideoModel(model, 'firefly')
}

/** 任意 Firefly 模型（图像或视频） */
export function isFireflyModelId(model: string): boolean {
  return isFireflyImageModel(model) || isFireflyVideoModel(model)
}

export function isImageModelId(model: string): boolean {
  const value = String(model || '').trim().toLowerCase()
  if (!value) return false
  if (isChannelVideoModel(value)) return false
  if (isChannelImageModel(value)) return true
  // 有视频族的旁路未知 rest（firefly-foo）仍按图像渠道宽口径放行
  if (!isDefaultChannel(channelOfModel(value))) return true
  return value.includes('image') || value.includes('dall-e') || value.includes('gpt-image')
}

export function resolveChatModels(settings: Settings | null | undefined): string[] {
  const fromCatalog = normalizeList(settings?.model_catalog?.chat_models)
  if (fromCatalog.length > 0) return fromCatalog
  return [...FALLBACK_CHAT_MODELS]
}

/**
 * 在已有图像列表上补齐某渠道图像族（不重复、不引入视频）。
 * 渠道默认模型（若有）+ 兜底表；注册表驱动，新增渠道自动生效。
 */
export function ensureChannelImageModels(
  models: string[],
  channelId: string,
  settings?: Settings | null,
): string[] {
  const base = normalizeList(models).filter((model) => !isChannelVideoModel(model))
  if (base.some((model) => isChannelImageModel(model, channelId))) return base

  const extras: string[] = []
  const defaultKey = DEFAULT_MODEL_KEY_BY_CHANNEL[channelId]
  if (defaultKey) {
    const settingsRecord = (settings ?? {}) as Record<string, unknown>
    const defaultModel = String(settingsRecord[defaultKey] || '').trim()
    if (defaultModel && isChannelImageModel(defaultModel, channelId)) {
      extras.push(defaultModel)
    }
  }
  extras.push(...(FALLBACK_IMAGE_MODELS_BY_CHANNEL[channelId] || []))
  return normalizeList([...base, ...extras])
}

/** 补齐 Firefly 图像模型（catalog 未注入时画图下拉仍可按渠道分组） */
export function ensureFireflyImageModels(
  models: string[],
  settings?: Settings | null,
): string[] {
  return ensureChannelImageModels(models, 'firefly', settings)
}

export function isVivifyImageModel(model: string): boolean {
  return isChannelImageModel(model, 'vivify')
}

/** 补齐 Vivify 图像模型（catalog 未注入时画图下拉仍可按渠道分组） */
export function ensureVivifyImageModels(
  models: string[],
  settings?: Settings | null,
): string[] {
  return ensureChannelImageModels(models, 'vivify', settings)
}

export function isGptimage2ImageModel(model: string): boolean {
  return isChannelImageModel(model, 'gptimage2')
}

/** 补齐 GPT Image 2 图像模型（catalog 未注入时画图下拉仍可按渠道分组） */
export function ensureGptimage2ImageModels(models: string[]): string[] {
  return ensureChannelImageModels(models, 'gptimage2')
}

export function resolveImageModels(settings: Settings | null | undefined): string[] {
  const fromImageConfig = normalizeList(settings?.image_generation?.model_options)
  const fromCatalog = normalizeList(settings?.model_catalog?.image_api_models)
  // 先过滤视频模型再判长度：纯视频配置不应把图像列表顶成空。
  const imageOnlyConfig = fromImageConfig.filter((model) => !isChannelVideoModel(model))
  let base: string[]
  if (imageOnlyConfig.length > 0) {
    base = imageOnlyConfig
  } else if (fromCatalog.length > 0) {
    base = fromCatalog
  } else {
    base = [...FALLBACK_IMAGE_MODELS]
  }
  return ensureBypassImageModels(base, settings)
}

/** 对旁路渠道逐一补齐族级兜底模型（注册表驱动；未启用渠道列表冗余但分组会隐藏） */
function ensureBypassImageModels(models: string[], settings?: Settings | null): string[] {
  let result = normalizeList(models).filter((model) => !isChannelVideoModel(model))
  for (const channel of listChannels()) {
    if (channel.is_default || !channel.enabled) continue
    if (!channel.capabilities.includes('image')) continue
    result = ensureChannelImageModels(result, channel.id, settings)
  }
  return result
}

/**
 * 视频模型列表：优先 settings.model_catalog.video_api_models；
 * 否则从 image 配置 / image_api_models / all_models 中筛各渠道视频族。
 */
export function resolveVideoModels(settings: Settings | null | undefined): string[] {
  const catalog = settings?.model_catalog
  const explicit = normalizeList(catalog?.video_api_models)
  if (explicit.length > 0) return explicit

  const candidates = [
    ...normalizeList(settings?.image_generation?.model_options),
    ...normalizeList(catalog?.image_api_models),
    ...normalizeList(catalog?.all_models),
    ...normalizeList(catalog?.chat_models),
  ]
  const videos = candidates.filter((model) => isChannelVideoModel(model))
  if (videos.length > 0) return videos
  return [...FALLBACK_VIDEO_MODELS]
}

/** 是否视频模型 id（读各渠道 video_families） */
export function isVideoModelId(model: string): boolean {
  return isChannelVideoModel(model)
}

import type { Settings } from '@/types/api'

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

/** Firefly 图像族标记（不含 firefly- 前缀），对齐 utils/helper.py */
const FIREFLY_IMAGE_FAMILY_MARKERS = ['nano-banana', 'gpt-image'] as const
/** Firefly 视频族标记（不含 firefly- 前缀），对齐 utils/helper.py */
const FIREFLY_VIDEO_FAMILY_MARKERS = ['sora2', 'veo31', 'kling'] as const

/** 取出 firefly-/firefly_ 后的 rest；非 Firefly 返回 null */
function fireflyModelRest(model: string): string | null {
  const value = String(model || '').trim().toLowerCase()
  if (value.startsWith('firefly-')) return value.slice('firefly-'.length)
  if (value.startsWith('firefly_')) return value.slice('firefly_'.length)
  return null
}

/**
 * 族标记匹配：等值 / 连字符 / 点号，以及族名后直接接数字（nano-banana2）。
 * 禁止把 nano-bananapro 这种无分隔拼写误判为 nano-banana 族。
 */
function matchesFireflyFamilyMarker(rest: string, marker: string): boolean {
  if (rest === marker) return true
  if (rest.startsWith(`${marker}-`) || rest.startsWith(`${marker}.`)) return true
  if (!rest.startsWith(marker)) return false
  const next = rest.charAt(marker.length)
  return !next || !/[a-z]/i.test(next)
}

/** Firefly 图像模型：nano-banana / gpt-image 族 */
export function isFireflyImageModel(model: string): boolean {
  const rest = fireflyModelRest(model)
  if (rest === null || !rest) return false
  return FIREFLY_IMAGE_FAMILY_MARKERS.some((marker) => matchesFireflyFamilyMarker(rest, marker))
}

/** Firefly 视频模型：sora2 / veo31 / kling 族（与图像族互斥） */
export function isFireflyVideoModel(model: string): boolean {
  const rest = fireflyModelRest(model)
  if (rest === null || !rest) return false
  if (FIREFLY_IMAGE_FAMILY_MARKERS.some((marker) => matchesFireflyFamilyMarker(rest, marker))) {
    return false
  }
  for (const marker of FIREFLY_VIDEO_FAMILY_MARKERS) {
    if (rest === marker || rest.startsWith(marker)) return true
  }
  return false
}

/** 任意 Firefly 模型（图像或视频） */
export function isFireflyModelId(model: string): boolean {
  return isFireflyImageModel(model) || isFireflyVideoModel(model)
}

export function isImageModelId(model: string): boolean {
  const value = String(model || '').trim().toLowerCase()
  if (!value) return false
  // 视频模型不当图像；图像族命中；其余 firefly- 前缀（未知族）仍按图像渠道宽口径放行
  if (isFireflyVideoModel(value)) return false
  if (isFireflyImageModel(value)) return true
  if (value.startsWith('firefly-') || value.startsWith('firefly_')) return true
  return value.includes('image') || value.includes('dall-e') || value.includes('gpt-image')
}

export function resolveChatModels(settings: Settings | null | undefined): string[] {
  const fromCatalog = normalizeList(settings?.model_catalog?.chat_models)
  if (fromCatalog.length > 0) return fromCatalog
  return [...FALLBACK_CHAT_MODELS]
}

/**
 * 在已有图像列表上补齐 Firefly 图像族（不重复、不引入视频）。
 * 用于 catalog/配置只有 ChatGPT 图像时，画图下拉仍能按渠道分组展示 Firefly。
 */
export function ensureFireflyImageModels(
  models: string[],
  settings?: Settings | null,
): string[] {
  const base = normalizeList(models).filter((model) => !isFireflyVideoModel(model))
  if (base.some(isFireflyImageModel)) return base

  const extras: string[] = []
  const fireflyDefault = String(settings?.firefly_default_model || '').trim()
  if (fireflyDefault && isFireflyImageModel(fireflyDefault)) {
    extras.push(fireflyDefault)
  }
  extras.push(...FALLBACK_FIREFLY_IMAGE_MODELS)
  return normalizeList([...base, ...extras])
}

export function isVivifyImageModel(model: string): boolean {
  const value = String(model || '').trim().toLowerCase()
  return value === 'vivify' || value.startsWith('vivify-') || value.startsWith('vivify_')
}

/** 补齐 Vivify 图像模型（catalog 未注入时画图下拉仍可按渠道分组） */
export function ensureVivifyImageModels(
  models: string[],
  settings?: Settings | null,
): string[] {
  const base = normalizeList(models).filter((model) => !isFireflyVideoModel(model))
  if (base.some(isVivifyImageModel)) return base

  const extras: string[] = []
  const vivifyDefault = String(settings?.vivify_default_model || '').trim()
  if (vivifyDefault && isVivifyImageModel(vivifyDefault)) {
    extras.push(vivifyDefault)
  }
  extras.push(...FALLBACK_VIVIFY_IMAGE_MODELS)
  return normalizeList([...base, ...extras])
}

export function resolveImageModels(settings: Settings | null | undefined): string[] {
  const fromImageConfig = normalizeList(settings?.image_generation?.model_options)
  // 图像配置/目录里若混入视频模型，一律剔除，避免画图下拉里出现 sora/veo
  const fromImageConfigImages = fromImageConfig.filter((model) => !isFireflyVideoModel(model))
  if (fromImageConfigImages.length > 0) {
    return ensureVivifyImageModels(ensureFireflyImageModels(fromImageConfigImages, settings), settings)
  }
  const fromCatalog = normalizeList(settings?.model_catalog?.image_api_models).filter(
    (model) => !isFireflyVideoModel(model),
  )
  if (fromCatalog.length > 0) {
    return ensureVivifyImageModels(ensureFireflyImageModels(fromCatalog, settings), settings)
  }
  return ensureVivifyImageModels(ensureFireflyImageModels([...FALLBACK_IMAGE_MODELS], settings), settings)
}

/**
 * 视频模型列表：优先 settings.model_catalog.video_api_models；
 * 否则从 image 配置 / image_api_models / all_models 中筛 Firefly 视频族。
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
  const videos = candidates.filter((model) => isFireflyVideoModel(model))
  if (videos.length > 0) return videos
  return [...FALLBACK_VIDEO_MODELS]
}

/** 是否视频模型 id（当前仅 Firefly 视频族） */
export function isVideoModelId(model: string): boolean {
  return isFireflyVideoModel(model)
}

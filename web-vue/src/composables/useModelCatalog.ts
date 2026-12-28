import { computed, ref } from 'vue'
import { modelsApi, type ModelCatalogLine, type ModelCatalogResponse } from '@/api/models'
import type { Settings } from '@/types/api'
import { isRetainedChannelId, setRuntimeModelChannels } from '@/config/channels'
import { isImageModelId, resolveImageModels } from '@/config/modelCatalog'

type SettingsResolver = () => Settings | null | undefined

const sharedCatalog = ref<ModelCatalogResponse | null>(null)
const loadError = ref<Error | null>(null)
const isLoading = ref(false)

let hasLoaded = false
let inflight: Promise<ModelCatalogResponse | null> | null = null
let requestSeq = 0

const DELETED_MODEL_PREFIXES = ['firefly-', 'gptimage2-', 'elss-', 'tokshub-']

function isAllowedCatalogModel(model: string): boolean {
  const lower = String(model || '').trim().toLowerCase()
  if (!lower) return false
  return !DELETED_MODEL_PREFIXES.some((prefix) => lower.startsWith(prefix))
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

function normalizeLines(raw: unknown): ModelCatalogLine[] {
  if (!Array.isArray(raw)) return []
  return raw
    .filter((item): item is Record<string, unknown> => Boolean(item && typeof item === 'object'))
    .map((item) => ({
      channel_id: String(item.channel_id || '').trim().toLowerCase(),
      line_id: String(item.line_id || '').trim().toLowerCase(),
      enabled: Boolean(item.enabled),
      wired: item.wired === undefined ? true : Boolean(item.wired),
      configured_accounts: Math.max(0, Number(item.configured_accounts || 0) || 0),
      available_accounts: Math.max(0, Number(item.available_accounts || 0) || 0),
      status: String(item.status || 'unavailable').trim(),
      supports_image: item.supports_image === undefined ? true : Boolean(item.supports_image),
      supports_edit: Boolean(item.supports_edit),
      models: normalizeList(item.models).filter(isAllowedCatalogModel),
    }))
    .filter((line) => Boolean(line.channel_id && line.line_id && isRetainedChannelId(line.channel_id)))
}

function normalizeCatalog(
  payload: ModelCatalogResponse | null | undefined,
  chatGptImageModelName?: string,
): ModelCatalogResponse | null {
  if (!payload) return null
  const lines = normalizeLines(payload.lines)
  const lineModelSet = new Set(lines.flatMap((line) => line.models))
  const keepModel = (model: string) => (
    isAllowedCatalogModel(model)
    && (lineModelSet.has(model) || isImageModelId(model, chatGptImageModelName))
  )
  const imageModels = normalizeList(payload.image_models).filter(keepModel)
  const allModels = normalizeList(payload.all_models).filter(keepModel)
  return {
    object: payload.object || 'model_catalog',
    image_models: imageModels,
    all_models: allModels.length ? allModels : [...imageModels],
    lines,
    source: {
      image: payload.source?.image || (imageModels.length ? 'runtime' : 'empty'),
    },
    openai_models_endpoint: payload.openai_models_endpoint || '/v1/models',
  }
}

export function useModelCatalog(resolveSettings: SettingsResolver) {
  const imageModels = computed(() => {
    const settings = resolveSettings()
    if (sharedCatalog.value) {
      const fromRuntime = normalizeList(sharedCatalog.value.image_models).filter(isAllowedCatalogModel)
      if (fromRuntime.length > 0) return fromRuntime
      const fromLines = normalizeList(
        (sharedCatalog.value.lines || [])
          .filter((line) => line.enabled)
          .flatMap((line) => line.models),
      )
      if (fromLines.length > 0) return fromLines
    }
    return resolveImageModels(settings)
  })

  const catalogLines = computed<ModelCatalogLine[]>(() => sharedCatalog.value?.lines || [])

  async function loadModelCatalog(force = false) {
    if (!force) {
      if (inflight) return inflight
      if (hasLoaded) return sharedCatalog.value
    }

    // force=true 时不复用旧 inflight，发起新请求并按递增序号防乱序覆盖
    const seq = ++requestSeq
    isLoading.value = true
    loadError.value = null

    const request = (async () => {
      try {
        const rawCatalog = await modelsApi.catalog()
        const configuredChatGptModel = String(resolveSettings()?.image_model_name || '').trim()
        const catalog = normalizeCatalog(rawCatalog, configuredChatGptModel)
        if (seq !== requestSeq) {
          return inflight ?? sharedCatalog.value
        }
        hasLoaded = true
        sharedCatalog.value = catalog
        setRuntimeModelChannels(catalog?.lines)
        loadError.value = null
        return catalog
      } catch (error) {
        if (seq !== requestSeq) {
          return inflight ?? sharedCatalog.value
        }
        // 请求失败时不锁死 hasLoaded；已有有效目录时保留上次缓存与自定义模型渠道映射
        loadError.value = error instanceof Error ? error : new Error('Failed to load model catalog')
        return sharedCatalog.value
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
    catalog: sharedCatalog,
    catalogLines,
    imageModels,
    isLoading,
    loadError,
    loadModelCatalog,
  }
}

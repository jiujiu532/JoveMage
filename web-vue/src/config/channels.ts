/**
 * 前端渠道描述符：类型 + 本地默认表。
 * 权威数据源是 GET /api/channels；本模块仅保留首版唯一支持的三个图片渠道：
 *   - chatgpt（Web / Codex 双图片线路，支持 image + edit）
 *   - vivify（文生图 image，credits 积分计量）
 *   - igly（文生图 image，credits 积分计量）
 * 任何未知 source_type 或未知/已删模型前缀一律返回 UNKNOWN_CHANNEL_ID ('unknown')，绝不静默回落到 chatgpt。
 */

import { computed, shallowRef, type ComputedRef } from 'vue'

export type ChannelCapability = 'image' | 'edit'
export type ChannelCredentialType = 'token' | 'cookie' | 'api_key'
export type ChannelMeterKind = 'quota' | 'credits'

/** 预设色板槽位（后端只给槽位名，前端映射样式） */
export type ChannelColorSlot = 'ember' | 'sky' | 'lime' | 'violet' | 'rose' | 'cyan'

export interface ChannelDescriptor {
  id: string
  name: string
  /** 渠道短名称（紧凑徽标/筛选标签使用） */
  short_name?: string
  /** iconify 图标名 */
  icon: string
  /** 预设色板槽位；ChatGPT 为 null（默认主体无色标） */
  color: ChannelColorSlot | string | null
  is_default: boolean
  credential_type: ChannelCredentialType
  registerable: false
  capabilities: ChannelCapability[]
  enabled: boolean
  meter_kind: ChannelMeterKind
  /** 硬积分渠道最便宜一档所需积分（可选）；quota 渠道为 undefined */
  min_cost?: number
  /** 运行时字段：来自 /api/channels */
  account_count?: number
  /** 新鲜 + 正常（调度口径） */
  healthy_count?: number
  /** status == 正常（展示口径） */
  normal_count?: number
  credits_total?: number
  /** 图像模型族标记 */
  image_families?: string[]
  /** 显式注册的图片模型列表 */
  image_models?: string[]
}

export type ChannelColorStyle = {
  solid: string
  softBg: string
  softFg: string
  border: string
}

/**
 * 渠道色板：槽位 → Bauhaus 友好色。
 */
export const CHANNEL_COLOR_PALETTE: Record<string, ChannelColorStyle> = {
  ember: {
    solid: 'var(--bauhaus-red, #ff4d4d)',
    softBg: 'color-mix(in srgb, var(--bauhaus-red, #ff4d4d) 14%, transparent)',
    softFg: 'var(--bauhaus-red, #ff4d4d)',
    border: 'color-mix(in srgb, var(--bauhaus-red, #ff4d4d) 40%, transparent)',
  },
  sky: {
    solid: 'var(--bauhaus-blue, #2d5da1)',
    softBg: 'color-mix(in srgb, var(--bauhaus-blue, #2d5da1) 14%, transparent)',
    softFg: 'var(--bauhaus-blue, #2d5da1)',
    border: 'color-mix(in srgb, var(--bauhaus-blue, #2d5da1) 40%, transparent)',
  },
  lime: {
    solid: '#5a8f2f',
    softBg: 'color-mix(in srgb, #5a8f2f 14%, transparent)',
    softFg: '#5a8f2f',
    border: 'color-mix(in srgb, #5a8f2f 40%, transparent)',
  },
  violet: {
    solid: '#7c5cbf',
    softBg: 'color-mix(in srgb, #7c5cbf 14%, transparent)',
    softFg: '#7c5cbf',
    border: 'color-mix(in srgb, #7c5cbf 40%, transparent)',
  },
  rose: {
    solid: '#c45c7a',
    softBg: 'color-mix(in srgb, #c45c7a 14%, transparent)',
    softFg: '#c45c7a',
    border: 'color-mix(in srgb, #c45c7a 40%, transparent)',
  },
  cyan: {
    solid: '#0e8a9e',
    softBg: 'color-mix(in srgb, #0e8a9e 14%, transparent)',
    softFg: '#0e8a9e',
    border: 'color-mix(in srgb, #0e8a9e 40%, transparent)',
  },
}

const COLOR_SLOT_ORDER: ChannelColorSlot[] = ['violet', 'cyan', 'sky', 'lime', 'ember', 'rose']

/** 首版唯一保留的三个渠道 ID */
export const RETAINED_CHANNEL_IDS = ['chatgpt', 'vivify', 'igly'] as const
export type RetainedChannelId = (typeof RETAINED_CHANNEL_IDS)[number]

/** 未知/未归属哨兵；不是注册表合法渠道 ID */
export const UNKNOWN_CHANNEL_ID = 'unknown'

/** 本地默认表（与 Go internal/channels/registry.go 严格对齐） */
export const DEFAULT_CHANNELS: readonly ChannelDescriptor[] = Object.freeze([
  {
    id: 'chatgpt',
    name: 'ChatGPT',
    short_name: 'ChatGPT',
    icon: 'mdi:chat-outline',
    color: null,
    is_default: true,
    credential_type: 'token',
    registerable: false,
    capabilities: ['image', 'edit'],
    enabled: true,
    meter_kind: 'quota',
    image_families: ['gpt-image'],
    image_models: [
      'gpt-image-2.6',
    ],
  },
  {
    id: 'vivify',
    name: 'Vivify',
    short_name: 'Vivify',
    icon: 'mdi:image-filter-center-focus',
    color: 'violet',
    is_default: false,
    credential_type: 'cookie',
    registerable: false,
    capabilities: ['image'],
    enabled: false,
    meter_kind: 'credits',
    image_families: ['gpt-image', 'nano-banana', 'wan', 'flux'],
    image_models: [
      'vivify-gpt-image-2',
      'vivify-gpt-image-2.5-flare',
      'vivify-gpt-image-2.5-sunburst',
      'vivify-gpt-image-1.5',
      'vivify-nano-banana-pro',
      'vivify-nano-banana-2',
      'vivify-wan-2.7-image',
      'vivify-flux-2',
    ],
  },
  {
    id: 'igly',
    name: 'igly',
    short_name: 'igly',
    icon: 'mdi:image-sync-outline',
    color: 'cyan',
    is_default: false,
    credential_type: 'cookie',
    registerable: false,
    capabilities: ['image'],
    enabled: false,
    meter_kind: 'credits',
    image_families: ['nano-banana', 'seedream', 'gpt-image'],
    image_models: [
      'igly-flash',
      'igly-nano-banana-2-lite',
      'igly-pro',
      'igly-nano-banana-2',
      'igly-gpt-image-2.5',
      'igly-gpt-image-2',
      'igly-seedream-5-lite',
      'igly-seedream-5-pro',
    ],
  },
] as const satisfies readonly ChannelDescriptor[])

const channelRegistry = shallowRef<ChannelDescriptor[]>(
  DEFAULT_CHANNELS.map((item) => ({ ...item })),
)

const DELETED_CHANNEL_MODEL_PREFIXES = ['firefly-', 'gptimage2-', 'elss-', 'tokshub-'] as const

// 运行时模型目录（GET /api/model-catalog）同步的模型（小写）→ 渠道映射，供未传参调用方准确归类自定义模型
const runtimeModelChannelMap = shallowRef<Map<string, string>>(new Map())

export function setRuntimeModelChannels(
  lines: ReadonlyArray<{ channel_id: string; models?: readonly string[] }> | null | undefined,
): void {
  const next = new Map<string, string>()
  if (Array.isArray(lines)) {
    for (const line of lines) {
      const channelId = cleanId(line?.channel_id)
      if (!channelId || !isRetainedChannelId(channelId)) continue
      for (const rawModel of line?.models || []) {
        const modelKey = cleanId(rawModel)
        if (!modelKey) continue
        if (DELETED_CHANNEL_MODEL_PREFIXES.some((prefix) => modelKey.startsWith(prefix))) continue
        next.set(modelKey, channelId)
      }
    }
  }
  runtimeModelChannelMap.value = next
}

function cleanId(value: unknown): string {
  return String(value || '').trim().toLowerCase()
}

export function isRetainedChannelId(value: unknown): value is RetainedChannelId {
  const id = cleanId(value)
  return (RETAINED_CHANNEL_IDS as readonly string[]).includes(id)
}

/** 供 computed 依赖：注册表更新后自动重算 Tab / 分组等 */
export function useChannelRegistry(): ComputedRef<ChannelDescriptor[]> {
  return computed(() => channelRegistry.value.map((item) => ({ ...item })))
}

function normalizeStringList(raw: unknown, fallback?: readonly string[], lower = true): string[] {
  const source = Array.isArray(raw) ? raw : fallback
  if (!source) return []
  const result: string[] = []
  for (const item of source) {
    const trimmed = String(item || '').trim()
    const value = lower ? trimmed.toLowerCase() : trimmed
    if (!value || result.includes(value)) continue
    result.push(value)
  }
  return result
}

function normalizeCapabilities(raw: unknown, fallback?: readonly ChannelCapability[]): ChannelCapability[] {
  const source = Array.isArray(raw) ? raw : fallback
  if (!source) return []
  const out: ChannelCapability[] = []
  for (const item of source) {
    const cap = cleanId(item)
    if ((cap === 'image' || cap === 'edit') && !out.includes(cap)) {
      out.push(cap)
    }
  }
  return out
}

function normalizeDescriptor(raw: Partial<ChannelDescriptor> & { id: string }): ChannelDescriptor {
  const id = cleanId(raw.id) || UNKNOWN_CHANNEL_ID
  const fromDefault = DEFAULT_CHANNELS.find((item) => item.id === id)
  const capabilities = normalizeCapabilities(raw.capabilities, fromDefault?.capabilities)

  const resolvedName = String(raw.name || fromDefault?.name || id).trim() || id
  const resolvedShortName = String(raw.short_name || fromDefault?.short_name || resolvedName).trim() || resolvedName

  return {
    id,
    name: resolvedName,
    short_name: resolvedShortName,
    icon: String(raw.icon || fromDefault?.icon || 'mdi:circle-outline').trim(),
    color: raw.color === undefined ? (fromDefault?.color ?? null) : raw.color,
    is_default: Boolean(raw.is_default ?? fromDefault?.is_default ?? false),
    credential_type: (raw.credential_type || fromDefault?.credential_type || 'token') as ChannelCredentialType,
    registerable: false,
    capabilities: capabilities.length ? capabilities : (fromDefault?.capabilities ? [...fromDefault.capabilities] : ['image']),
    enabled: raw.enabled === undefined ? (fromDefault?.enabled ?? true) : Boolean(raw.enabled),
    meter_kind: (raw.meter_kind || fromDefault?.meter_kind || 'quota') as ChannelMeterKind,
    min_cost: raw.min_cost != null && Number.isFinite(Number(raw.min_cost)) ? Number(raw.min_cost) : undefined,
    account_count: raw.account_count,
    healthy_count: raw.healthy_count,
    normal_count: raw.normal_count,
    credits_total: raw.credits_total,
    image_families: normalizeStringList(raw.image_families, fromDefault?.image_families, true),
    image_models: normalizeStringList(raw.image_models, fromDefault?.image_models, false),
  }
}

export function listChannels(): ChannelDescriptor[] {
  return channelRegistry.value.map((item) => ({ ...item }))
}

export function listEnabledChannels(): ChannelDescriptor[] {
  return listChannels().filter((item) => item.enabled)
}

export function unionEnabledCapabilities(): ChannelCapability[] {
  const set = new Set<ChannelCapability>()
  for (const channel of listEnabledChannels()) {
    for (const cap of channel.capabilities || []) {
      if (cap === 'image' || cap === 'edit') set.add(cap)
    }
  }
  return Array.from(set)
}

export function enabledHasCapability(capability: ChannelCapability): boolean {
  return unionEnabledCapabilities().includes(capability)
}

export function listBypassChannels(): ChannelDescriptor[] {
  return listChannels().filter((item) => !item.is_default)
}

export function listEnabledBypassChannels(): ChannelDescriptor[] {
  return listEnabledChannels().filter((item) => !item.is_default)
}

export function getChannel(id: string | null | undefined): ChannelDescriptor | undefined {
  const needle = cleanId(id)
  if (!needle) return undefined
  return channelRegistry.value.find((item) => item.id === needle)
}

export function getDefaultChannel(): ChannelDescriptor {
  return channelRegistry.value.find((item) => item.is_default)
    || channelRegistry.value[0]
    || { ...DEFAULT_CHANNELS[0] }
}

export function channelMeterKind(id: string | null | undefined): ChannelMeterKind {
  const resolved = getChannel(id) || getChannel(resolveAccountChannelId(id))
  return resolved?.meter_kind || 'quota'
}

export function channelCredentialType(id: string | null | undefined): ChannelCredentialType {
  const resolved = getChannel(id) || getChannel(resolveAccountChannelId(id))
  return resolved?.credential_type || 'token'
}

export function channelSupportsEdit(id: string | null | undefined): boolean {
  return Boolean(getChannel(id)?.capabilities.includes('edit'))
}

export function isDefaultChannel(id: string | null | undefined): boolean {
  const needle = cleanId(id)
  if (!needle) return false
  const descriptor = getChannel(needle)
  return Boolean(descriptor?.is_default)
}

/**
 * 用后端 GET /api/channels 响应替换本地注册表（仅接纳首版保留的三个渠道）。
 */
export function setChannelsFromApi(channels: unknown): ChannelDescriptor[] {
  if (!Array.isArray(channels) || channels.length === 0) {
    return listChannels()
  }
  const next: ChannelDescriptor[] = []
  const seen = new Set<string>()
  for (const raw of channels) {
    if (!raw || typeof raw !== 'object') continue
    const source = raw as Partial<ChannelDescriptor>
    const id = cleanId(source.id)
    if (!id || !isRetainedChannelId(id) || seen.has(id)) continue
    seen.add(id)
    next.push(normalizeDescriptor({ ...source, id }))
  }
  if (!next.length) return listChannels()
  for (const fallback of DEFAULT_CHANNELS) {
    if (seen.has(fallback.id)) continue
    seen.add(fallback.id)
    next.push(normalizeDescriptor({ ...fallback, id: fallback.id }))
  }
  if (!next.some((item) => item.is_default)) {
    next[0] = { ...next[0], is_default: true, color: null }
  }
  channelRegistry.value = next
  return listChannels()
}

export function resetChannelsToDefault(): void {
  channelRegistry.value = DEFAULT_CHANNELS.map((item) => ({ ...item }))
  runtimeModelChannelMap.value = new Map()
}

function deriveChannelFromSourceType(source: string): string {
  if (source === 'web' || source === 'codex' || source === 'chatgpt') {
    return getChannel('chatgpt') ? 'chatgpt' : UNKNOWN_CHANNEL_ID
  }
  const entry = getChannel(source)
  if (entry && !entry.is_default) {
    return entry.id
  }
  return UNKNOWN_CHANNEL_ID
}

/**
 * 账号 source_type / channel_id → 渠道 id（严格对齐 Go ResolveAccountSourceAndChannel）。
 * 未知或已删来源一律返回 'unknown'，绝不静默回落到 chatgpt。
 */
export function resolveAccountChannelId(sourceType: unknown, explicitChannelId?: unknown): string {
  const src = cleanId(sourceType)
  const ch = cleanId(explicitChannelId)

  if (ch) {
    const channelEntry = getChannel(ch)
    if (!channelEntry) return UNKNOWN_CHANNEL_ID
    if (!src) return channelEntry.id
    const derived = deriveChannelFromSourceType(src)
    return derived === channelEntry.id ? channelEntry.id : UNKNOWN_CHANNEL_ID
  }

  if (!src) return UNKNOWN_CHANNEL_ID
  return deriveChannelFromSourceType(src)
}

/**
 * 模型 id → 渠道 id（严格对齐 Go Registry.ResolveImageModel / ChannelForModel）。
 * 支持 codex-gpt-image-* 以及当前配置的合法自定义 ChatGPT 模型名归属 chatgpt；
 * 未知或已删渠道前缀模型一律返回 'unknown'，绝不回落到 chatgpt。
 */
export function channelOfModel(model: string, chatGptImageModelName?: string): string {
  const value = String(model || '').trim().toLowerCase()
  if (!value) return UNKNOWN_CHANNEL_ID
  if (DELETED_CHANNEL_MODEL_PREFIXES.some((prefix) => value.startsWith(prefix))) {
    return UNKNOWN_CHANNEL_ID
  }

  // 1. 优先精确匹配各保留渠道显式登记的 image_models
  for (const channel of channelRegistry.value) {
    const models = channel.image_models || []
    if (models.some((item) => item.trim().toLowerCase() === value)) {
      return channel.id
    }
  }

  // 2. 保留旁路渠道命名前缀（仅限当前注册表中的非默认保留渠道：vivify-* / igly-*）
  for (const channel of channelRegistry.value) {
    if (channel.is_default) continue
    if (value.startsWith(`${channel.id}-`)) {
      return channel.id
    }
  }

  // 3. 当前显式配置的 ChatGPT 对外模型名（无旁路/已删前缀冲突时识别为 chatgpt）
  const configuredChatGpt = cleanId(chatGptImageModelName)
  if (configuredChatGpt && value === configuredChatGpt && getChannel('chatgpt')) {
    return 'chatgpt'
  }

  // 4. 运行时模型目录中登记的所属渠道（兼容非 gpt-image-* 的合法自定义模型）
  const runtimeChannel = runtimeModelChannelMap.value.get(value)
  if (runtimeChannel && getChannel(runtimeChannel)) {
    return runtimeChannel
  }

  // 5. ChatGPT 双线路合法图片模型前缀：gpt-image-* 与 codex-gpt-image-*
  if (
    getChannel('chatgpt')
    && (value === 'gpt-image' || value.startsWith('gpt-image-') || value.startsWith('codex-gpt-image-'))
  ) {
    return 'chatgpt'
  }

  return UNKNOWN_CHANNEL_ID
}

/**
 * 解析图片模型的内部执行线路：
 *   - chatgpt：codex-gpt-image-* → 'codex'，其余合法图片模型 → 'web'
 *   - vivify / igly → 与渠道 id 相同
 *   - 未知模型 → ''
 */
export function lineOfModel(model: string, chatGptImageModelName?: string): string {
  const cid = channelOfModel(model, chatGptImageModelName)
  if (cid === UNKNOWN_CHANNEL_ID) return ''
  if (cid === 'chatgpt') {
    return String(model || '').trim().toLowerCase().startsWith('codex-') ? 'codex' : 'web'
  }
  return cid
}

export function resolvePublicChannelId(
  channel?: unknown,
  model?: unknown,
  chatGptImageModelName?: string,
): string {
  const explicit = cleanId(channel)
  if (explicit && getChannel(explicit)) return explicit
  const modelText = String(model || '').trim()
  if (!modelText) return UNKNOWN_CHANNEL_ID
  const projected = channelOfModel(modelText, chatGptImageModelName)
  return getChannel(projected) ? projected : UNKNOWN_CHANNEL_ID
}

export function channelShortName(channel: ChannelDescriptor | string | null | undefined): string {
  const descriptor = typeof channel === 'string' || !channel ? getChannel(channel as string) : channel
  if (!descriptor) return typeof channel === 'string' ? channel : ''
  return descriptor.short_name || descriptor.name
}

export function buildChannelFilterOptions(options?: {
  allLabel?: string
  includeDefault?: boolean
}): Array<{ label: string; value: string }> {
  const allLabel = options?.allLabel || '全部渠道'
  const includeDefault = options?.includeDefault !== false
  const items: Array<{ label: string; value: string }> = [
    { label: allLabel, value: 'all' },
  ]
  for (const channel of listEnabledChannels()) {
    if (!includeDefault && channel.is_default) continue
    items.push({
      label: channelShortName(channel),
      value: channel.id,
    })
  }
  return items
}

export function getChannelColorStyle(channel: ChannelDescriptor | string | null | undefined): ChannelColorStyle | null {
  const descriptor = typeof channel === 'string' || !channel ? getChannel(channel as string) : channel
  if (!descriptor || descriptor.is_default || !descriptor.color) return null
  const slot = String(descriptor.color)
  if (CHANNEL_COLOR_PALETTE[slot]) return CHANNEL_COLOR_PALETTE[slot]
  const bypass = listBypassChannels()
  const index = Math.max(0, bypass.findIndex((item) => item.id === descriptor.id))
  const fallback = COLOR_SLOT_ORDER[index % COLOR_SLOT_ORDER.length]
  return CHANNEL_COLOR_PALETTE[fallback]
}

export function shouldBadgeChannel(channel: ChannelDescriptor | string | null | undefined): boolean {
  const descriptor = typeof channel === 'string' || !channel ? getChannel(channel as string) : channel
  if (!descriptor) return false
  return !descriptor.is_default
}

export function buildChannelTabOptions(counts?: Record<string, number>): Array<{ label: string; value: string; count?: number }> {
  const tabs: Array<{ label: string; value: string; count?: number }> = [
    {
      label: '全部',
      value: 'all',
      count: counts?.all,
    },
  ]
  for (const channel of listChannels()) {
    if (!channel.enabled) continue
    tabs.push({
      label: channelShortName(channel),
      value: channel.id,
      count: counts?.[channel.id],
    })
  }
  return tabs
}

export function groupImageModelsByChannel(
  models: string[],
  chatGptImageModelName?: string,
): Array<{ channelId: string; label: string; options: Array<{ label: string; value: string }> }> {
  const buckets = new Map<string, Array<{ label: string; value: string }>>()

  for (const model of models) {
    const value = String(model || '').trim()
    if (!value) continue
    const channelId = channelOfModel(value, chatGptImageModelName)
    if (channelId === UNKNOWN_CHANNEL_ID) continue
    const list = buckets.get(channelId) || []
    list.push({ label: value, value })
    buckets.set(channelId, list)
  }

  const groups: Array<{ channelId: string; label: string; options: Array<{ label: string; value: string }> }> = []
  for (const channel of listEnabledChannels()) {
    if (!channel.capabilities.includes('image')) continue
    const optionsForChannel = buckets.get(channel.id)
    if (!optionsForChannel?.length) continue
    groups.push({
      channelId: channel.id,
      label: channel.name,
      options: optionsForChannel,
    })
  }
  return groups
}

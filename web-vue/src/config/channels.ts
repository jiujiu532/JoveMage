/**
 * 前端渠道描述符：类型 + 本地默认表。
 * 权威数据源最终是 GET /api/channels；本模块是消费它的类型与兜底默认值层。
 * 后端接口未就绪时，页面用 DEFAULT_CHANNELS 渲染；就绪后调用 setChannelsFromApi。
 */

import { computed, shallowRef, type ComputedRef } from 'vue'

export type ChannelCapability = 'chat' | 'image' | 'video' | 'edit'
export type ChannelCredentialType = 'token' | 'cookie' | 'api_key'
export type ChannelMeterKind = 'quota' | 'credits'

/** 预设色板槽位（后端只给槽位名，前端映射样式；禁止渠道自定义色） */
export type ChannelColorSlot = 'ember' | 'sky' | 'lime' | 'violet' | 'rose'

export interface ChannelDescriptor {
  id: string
  name: string
  /** iconify 图标名，如 mdi:fire */
  icon: string
  /** 预设色板槽位；ChatGPT 为 null（默认即无标） */
  color: ChannelColorSlot | string | null
  is_default: boolean
  credential_type: ChannelCredentialType
  registerable: boolean
  capabilities: ChannelCapability[]
  enabled: boolean
  meter_kind: ChannelMeterKind
  /** 硬积分渠道最便宜一档所需积分（后端透出，用于「余额不足=限流」展示）；quota 渠道为 undefined */
  min_cost?: number
  /** 运行时字段：来自 /api/channels，本地表可无 */
  account_count?: number
  /** 新鲜 + 正常（调度口径） */
  healthy_count?: number
  /** status==正常（展示口径，不卡新鲜度） */
  normal_count?: number
  credits_total?: number
  /** 模型族标记（不含 `{id}-` 前缀）：本渠道哪些 rest 算图像/视频，供 image/video 互斥分类。主体渠道可空 */
  image_families?: string[]
  video_families?: string[]
  /** 账号导入模式（档案驱动导入入口）；如 firefly 的 Express Cookie。缺省=无专属导入入口 */
  import_mode?: string
}

export type ChannelColorStyle = {
  /** CSS color for solid fills / icons */
  solid: string
  /** soft background */
  softBg: string
  /** foreground on soft bg */
  softFg: string
  /** border */
  border: string
}

/**
 * 渠道色板：槽位 → Bauhaus 友好色。
 * 旁路渠道按注册顺序轮转；ChatGPT 不入色板。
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
}

const COLOR_SLOT_ORDER: ChannelColorSlot[] = ['ember', 'sky', 'lime', 'violet', 'rose']

/** 本地默认表（与后端 registry 对齐）；后端未就绪时的兜底 */
export const DEFAULT_CHANNELS: readonly ChannelDescriptor[] = Object.freeze([
  {
    id: 'chatgpt',
    name: 'ChatGPT',
    icon: 'mdi:chat-outline',
    color: null,
    is_default: true,
    credential_type: 'token',
    registerable: true,
    // edit：ChatGPT 支持参考图/图生图；无 edit 时 Studio 会藏参考图入口
    capabilities: ['chat', 'image', 'edit'],
    enabled: true,
    meter_kind: 'quota',
  },
  {
    id: 'firefly',
    name: 'Adobe Firefly',
    icon: 'mdi:fire',
    color: 'ember',
    is_default: false,
    credential_type: 'cookie',
    registerable: false,
    capabilities: ['image', 'edit', 'video'],
    enabled: true,
    meter_kind: 'credits',
    image_families: ['nano-banana', 'gpt-image'],
    video_families: ['sora2', 'veo31', 'kling'],
    import_mode: 'firefly_cookie',
  },
  {
    id: 'vivify',
    name: 'Vivify',
    icon: 'mdi:image-filter-center-focus',
    color: 'violet',
    is_default: false,
    credential_type: 'cookie',
    registerable: true,
    capabilities: ['image', 'edit'],
    enabled: false,
    meter_kind: 'credits',
    image_families: ['gpt-image'],
    video_families: [],
  },
  {
    id: 'gptimage2',
    name: 'GPT Image 2',
    icon: 'mdi:image-multiple-outline',
    color: 'rose',
    is_default: false,
    credential_type: 'cookie',  // 显示列展示 cookie；生图主凭证 api_key（credential_field）
    registerable: true,
    capabilities: ['image'],
    enabled: false,
    meter_kind: 'credits',
    image_families: ['gpt-image'],
    video_families: [],
  },
  {
    id: 'elss',
    name: 'ELSS',
    icon: 'mdi:image-outline',
    color: 'sky',
    is_default: false,
    credential_type: 'token',
    registerable: true,
    capabilities: ['image', 'edit'],
    enabled: false,
    meter_kind: 'credits',
    image_families: ['gpt-image'],
    video_families: [],
  },
  {
    id: 'tokshub',
    name: 'ToksHub',
    icon: 'mdi:image-multiple-outline',
    color: 'lime',
    is_default: false,
    credential_type: 'token',
    registerable: true,
    capabilities: ['image', 'edit'],
    enabled: false,
    meter_kind: 'credits',
    image_families: ['gpt-image'],
    video_families: [],
  },
] as const satisfies readonly ChannelDescriptor[])

/** 运行时注册表（响应式）；初始=本地默认，可被 setChannelsFromApi 替换 */
const channelRegistry = shallowRef<ChannelDescriptor[]>(
  DEFAULT_CHANNELS.map((item) => ({ ...item })),
)

function cleanId(value: unknown): string {
  return String(value || '').trim().toLowerCase()
}

/** 供 computed 依赖：注册表更新后自动重算 Tab / 分组等 */
export function useChannelRegistry(): ComputedRef<ChannelDescriptor[]> {
  return computed(() => channelRegistry.value.map((item) => ({ ...item })))
}

function normalizeFamilyList(raw: unknown, fallback?: readonly string[]): string[] {
  const source = Array.isArray(raw) ? raw : fallback
  if (!source) return []
  const result: string[] = []
  for (const item of source) {
    const value = String(item || '').trim().toLowerCase()
    if (!value || result.includes(value)) continue
    result.push(value)
  }
  return result
}

function normalizeDescriptor(raw: Partial<ChannelDescriptor> & { id: string }): ChannelDescriptor {
  const id = cleanId(raw.id) || 'unknown'
  const fromDefault = DEFAULT_CHANNELS.find((item) => item.id === id)
  const capabilities = Array.isArray(raw.capabilities)
    ? raw.capabilities.map((item) => String(item || '').trim().toLowerCase()).filter(Boolean) as ChannelCapability[]
    : fromDefault?.capabilities || []

  return {
    id,
    name: String(raw.name || fromDefault?.name || id).trim() || id,
    icon: String(raw.icon || fromDefault?.icon || 'mdi:circle-outline').trim(),
    color: raw.color === undefined ? (fromDefault?.color ?? null) : raw.color,
    is_default: Boolean(raw.is_default ?? fromDefault?.is_default ?? false),
    credential_type: (raw.credential_type || fromDefault?.credential_type || 'token') as ChannelCredentialType,
    registerable: Boolean(raw.registerable ?? fromDefault?.registerable ?? false),
    capabilities: capabilities.length ? capabilities : (fromDefault?.capabilities || []),
    enabled: raw.enabled === undefined ? (fromDefault?.enabled ?? true) : Boolean(raw.enabled),
    meter_kind: (raw.meter_kind || fromDefault?.meter_kind || 'quota') as ChannelMeterKind,
    min_cost: raw.min_cost != null && Number.isFinite(Number(raw.min_cost)) ? Number(raw.min_cost) : undefined,
    account_count: raw.account_count,
    healthy_count: raw.healthy_count,
    normal_count: raw.normal_count,
    credits_total: raw.credits_total,
    image_families: normalizeFamilyList(raw.image_families, fromDefault?.image_families),
    video_families: normalizeFamilyList(raw.video_families, fromDefault?.video_families),
    import_mode: String(raw.import_mode ?? fromDefault?.import_mode ?? '').trim() || undefined,
  }
}

/** 当前渠道表（副本，避免外部原地改坏注册表） */
export function listChannels(): ChannelDescriptor[] {
  return channelRegistry.value.map((item) => ({ ...item }))
}

/** 仅启用渠道 */
export function listEnabledChannels(): ChannelDescriptor[] {
  return listChannels().filter((item) => item.enabled)
}

/**
 * Studio 能力面 = 所有启用渠道 capabilities 的并集。
 * 用于能力驱动 UI：edit → 图生图入口，video → 视频模式等。
 */
export function unionEnabledCapabilities(): ChannelCapability[] {
  const set = new Set<ChannelCapability>()
  for (const channel of listEnabledChannels()) {
    for (const cap of channel.capabilities || []) {
      if (cap) set.add(cap)
    }
  }
  return Array.from(set)
}

export function enabledHasCapability(capability: ChannelCapability): boolean {
  return unionEnabledCapabilities().includes(capability)
}

/** 旁路渠道（非默认主体；含未启用，便于设置页打开开关） */
export function listBypassChannels(): ChannelDescriptor[] {
  return listChannels().filter((item) => !item.is_default)
}

/** 已启用的旁路渠道（概览卡 / 筛选下拉用：缺席=不出现） */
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

/**
 * 「翻档案」辅助：按渠道 id 读描述符的性质字段，而不是认名字（=== 'firefly'）。
 * 加新渠道时只需在注册表登记对应字段，这些判断全部自动生效。
 * 拿不到描述符时给保守兜底（quota/token/非默认），与 normalizeDescriptor 的缺省一致。
 */
export function channelMeterKind(id: string | null | undefined): ChannelMeterKind {
  return getChannel(id)?.meter_kind || 'quota'
}

export function channelCredentialType(id: string | null | undefined): ChannelCredentialType {
  return getChannel(id)?.credential_type || 'token'
}

/** 渠道账号导入模式（缺省 null=无专属导入入口） */
export function channelImportMode(id: string | null | undefined): string | null {
  const mode = getChannel(id)?.import_mode
  return mode ? String(mode).trim() : null
}

export function isDefaultChannel(id: string | null | undefined): boolean {
  const needle = cleanId(id)
  if (!needle || needle === 'all') return true
  const descriptor = getChannel(needle)
  if (descriptor) return descriptor.is_default
  // 未登记的渠道：与 resolveAccountChannelId 的兜底一致，归入主体
  return true
}

/**
 * 用后端 /api/channels 响应替换本地表。
 * 失败/空数组时保持本地默认，避免整页空。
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
    if (!id || seen.has(id)) continue
    seen.add(id)
    next.push(normalizeDescriptor({ ...source, id }))
  }
  if (!next.length) return listChannels()
  // 补齐本地默认表中后端未返回的渠道（新渠道后端未就绪时仍出现在设置页 Tab）
  for (const fallback of DEFAULT_CHANNELS) {
    if (seen.has(fallback.id)) continue
    seen.add(fallback.id)
    next.push(normalizeDescriptor({ ...fallback, id: fallback.id }))
  }
  // 保证至少有一个 default
  if (!next.some((item) => item.is_default)) {
    next[0] = { ...next[0], is_default: true, color: null }
  }
  channelRegistry.value = next
  return listChannels()
}

/** 恢复本地默认表（测试 / 回退） */
export function resetChannelsToDefault(): void {
  channelRegistry.value = DEFAULT_CHANNELS.map((item) => ({ ...item }))
}

/**
 * 账号 source_type → 渠道 id。
 * firefly → firefly；其余 ChatGPT 来源（web/oauth_login/codex/manual…）→ chatgpt。
 */
export function resolveAccountChannelId(sourceType: unknown): string {
  const value = cleanId(sourceType)
  if (!value || value === 'all') return getDefaultChannel().id
  if (getChannel(value)) return value
  // 兼容后端 chatgpt 筛选桶：非旁路一律归主体
  if (value === 'chatgpt') return 'chatgpt'
  return getDefaultChannel().id
}

/**
 * 模型 id → 渠道 id（命名空间约定：旁路 `{channel}-*`，ChatGPT 无前缀）。
 * 保留 isFireflyImageModel 等细粒度判断给路由；此处只做分组归属。
 */
export function channelOfModel(model: string): string {
  const value = String(model || '').trim().toLowerCase()
  if (!value) return getDefaultChannel().id
  for (const channel of channelRegistry.value) {
    if (channel.is_default) continue
    if (value === channel.id || value.startsWith(`${channel.id}-`) || value.startsWith(`${channel.id}_`)) {
      return channel.id
    }
  }
  return getDefaultChannel().id
}

/** 图库缺身份哨兵；不是注册表 id，筛选「某渠道」时不得命中 */
export const UNKNOWN_CHANNEL_ID = 'unknown'

/**
 * 图库公共身份：合法注册表 channel，否则非空 model 走 channelOfModel。
 * 空 model 不送进 channelOfModel，避免「无前缀即 chatgpt」。
 */
export function resolvePublicChannelId(channel?: unknown, model?: unknown): string {
  const explicit = cleanId(channel)
  if (explicit && getChannel(explicit)) return explicit
  const modelText = String(model || '').trim()
  if (!modelText) return UNKNOWN_CHANNEL_ID
  const projected = channelOfModel(modelText)
  if (getChannel(projected)) return projected
  return UNKNOWN_CHANNEL_ID
}

/**
 * 短展示名：Adobe Firefly → Firefly；主体保留 ChatGPT。
 * UI 徽标/Tab/卡片标题用，避免长名撑破布局。
 */
export function channelShortName(channel: ChannelDescriptor | string | null | undefined): string {
  const descriptor = typeof channel === 'string' || !channel ? getChannel(channel as string) : channel
  if (!descriptor) return typeof channel === 'string' ? channel : ''
  if (descriptor.id === 'firefly') return 'Firefly'
  if (descriptor.id === 'vivify') return 'Vivify'
  return descriptor.name
}

/**
 * 渠道筛选下拉：全部 + 启用渠道。
 * 未启用渠道不出现（空状态原则）。
 */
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
  // 未知槽位：按 id 稳定轮转，避免花屏
  const bypass = listBypassChannels()
  const index = Math.max(0, bypass.findIndex((item) => item.id === descriptor.id))
  const fallback = COLOR_SLOT_ORDER[index % COLOR_SLOT_ORDER.length]
  return CHANNEL_COLOR_PALETTE[fallback]
}

/** 是否应在 UI 上「上色/打标」（主体默认渠道 = 否） */
export function shouldBadgeChannel(channel: ChannelDescriptor | string | null | undefined): boolean {
  const descriptor = typeof channel === 'string' || !channel ? getChannel(channel as string) : channel
  if (!descriptor) return false
  return !descriptor.is_default
}

/**
 * 账号页顶部 Tab 选项：全部 + 各渠道。
 * counts 可从本地统计或将来 /api/channels.account_count 注入。
 */
export function buildChannelTabOptions(counts?: Record<string, number>): Array<{ label: string; value: string; count?: number }> {
  // 数字只走 count 角标，label 不再嵌套「· N」，避免双重计数
  const tabs: Array<{ label: string; value: string; count?: number }> = [
    {
      label: '全部',
      value: 'all',
      count: counts?.all,
    },
  ]
  for (const channel of listChannels()) {
    // 渠道关掉则 Tab 不出现（空状态原则：不出现而非灰掉）
    if (!channel.enabled) continue
    // Tab 展示短名：Adobe Firefly → Firefly
    const shortName = channel.id === 'firefly' ? 'Firefly' : channel.name
    tabs.push({
      label: shortName,
      value: channel.id,
      count: counts?.[channel.id],
    })
  }
  return tabs
}

/**
 * Studio 图像模型分组：按启用渠道 + image 能力切分。
 * 保留调用方用 isFireflyImageModel 过滤视频模型后再传入。
 */
export function groupImageModelsByChannel(
  models: string[],
  options?: {
    /** 返回 true 表示该模型归属旁路渠道图像（默认：channelOfModel !== default） */
    isBypassImageModel?: (model: string) => boolean
  },
): Array<{ channelId: string; label: string; options: Array<{ label: string; value: string }> }> {
  const isBypassImageModel = options?.isBypassImageModel
  const buckets = new Map<string, Array<{ label: string; value: string }>>()

  for (const model of models) {
    const value = String(model || '').trim()
    if (!value) continue
    let channelId = channelOfModel(value)
    // 调用方可收窄：例如 firefly 视频模型不应进图像组
    if (isBypassImageModel && channelId !== getDefaultChannel().id && !isBypassImageModel(value)) {
      channelId = getDefaultChannel().id
    }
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

/**
 * Studio 视频模型分组：按启用渠道 + video 能力切分。
 * 调用方应只传入视频模型列表。
 */
export function groupVideoModelsByChannel(
  models: string[],
): Array<{ channelId: string; label: string; options: Array<{ label: string; value: string }> }> {
  const buckets = new Map<string, Array<{ label: string; value: string }>>()
  for (const model of models) {
    const value = String(model || '').trim()
    if (!value) continue
    const channelId = channelOfModel(value)
    const list = buckets.get(channelId) || []
    list.push({ label: value, value })
    buckets.set(channelId, list)
  }
  const groups: Array<{ channelId: string; label: string; options: Array<{ label: string; value: string }> }> = []
  for (const channel of listEnabledChannels()) {
    if (!channel.capabilities.includes('video')) continue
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

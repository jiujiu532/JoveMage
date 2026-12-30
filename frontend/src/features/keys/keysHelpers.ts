import {
  ConsoleServiceError,
  type ApiKeyCreateInput,
  type ApiKeyRecord,
  type ApiKeyRouteId,
  type ApiKeyUpdateInput,
  type ApiKeyUsageSummary,
  type ChannelCatalogEntry,
} from '@/contracts/console'
import {
  looksLikeCredentialString,
  maskEmbeddedCredentials,
} from '@/api/schemas'
import { formatChannelLabel } from '@/lib/formatters'
import {
  areIpListsEqual,
  formatIpListToText,
  isValidGeneration,
  normalizeIpTextareaForCompare,
  parseAndValidateIpListText,
  type IpListValidationError,
} from '@/lib/ipPolicyValidation'
import type { AccountChannel, KeysStatusFilter } from '@/lib/routes'

export type KeyChannelMode = 'all' | 'selected' | 'legacy_none'
export type KeyRouteMode = 'auto' | 'web' | 'codex'

export type EditableKeyField =
  | 'name'
  | 'enabled'
  | 'allowedChannels'
  | 'allowedRoutes'
  | 'ipAllow'
  | 'ipDeny'

export interface KeyFormDraft {
  name: string
  enabled: boolean
  channelMode: KeyChannelMode
  selectedChannels: string[]
  routeMode: KeyRouteMode
  ipAllowText: string
  ipDenyText: string
}

export type ApiKeyPatchFields = Omit<
  ApiKeyUpdateInput,
  'expectedGeneration' | 'idempotencyKey'
>

export interface KeyFormValidationResult {
  valid: boolean
  trimmedName: string
  normalizedChannels: string[]
  ipAllowEntries: string[]
  ipDenyEntries: string[]
  nameError: string | null
  channelsError: string | null
  ipAllowErrors: IpListValidationError[]
  ipDenyErrors: IpListValidationError[]
}

export interface KeyPatchDiffResult {
  validation: KeyFormValidationResult
  patchFields: ApiKeyPatchFields
  editedFields: EditableKeyField[]
}

export interface KeyFieldDiffRow {
  field: EditableKeyField
  label: string
  baselineText: string
  serverLatestText: string
  userPendingText: string | null
  changedByOther: boolean
  editedByUser: boolean
}

export type KeyWriteErrorKind =
  | 'generation_conflict'
  | 'idempotency_conflict'
  | 'secret_replay_unavailable'
  | 'outcome_unknown'
  | 'not_found'
  | 'validation'
  | 'other'

export interface ClassifiedKeyWriteError {
  kind: KeyWriteErrorKind
  message: string
  conflictGeneration: number | null
}

export const FALLBACK_CHANNEL_CATALOG: readonly ChannelCatalogEntry[] = [
  {
    id: 'chatgpt',
    name: 'ChatGPT',
    shortName: 'ChatGPT',
    enabled: true,
    routesLabel: 'Web / Codex',
    meterKind: 'quota',
  },
  {
    id: 'vivify',
    name: 'Vivify',
    shortName: 'Vivify',
    enabled: true,
    routesLabel: 'Vivify',
    meterKind: 'credits',
  },
  {
    id: 'igly',
    name: 'igly',
    shortName: 'igly',
    enabled: true,
    routesLabel: 'igly',
    meterKind: 'credits',
  },
] as const

export const SINGLE_KEY_IP_POLICY_HINT =
  '黑名单优先；若全局白名单与单密钥白名单均非空，请求需同时命中两者（全局名单请在访问控制设置中维护）。'

export const POST_WRITE_RELOAD_FAILED_NOTICE =
  '操作已生效，但刷新最新列表与累计用量失败，请稍后手动刷新核实，切勿误判历史用量清零或重复提交。'

export const SECRET_ONE_TIME_WARNING =
  '关闭后无法再次查看完整密钥，若遗失只能通过轮换生成新密钥。'

export function generateKeyIdempotencyKey(action: string): string {
  if (
    typeof crypto !== 'undefined' &&
    typeof crypto.randomUUID === 'function'
  ) {
    return `jm-key-${action}-${crypto.randomUUID()}`
  }
  const rand = Math.random().toString(36).slice(2, 10)
  return `jm-key-${action}-${Date.now().toString(36)}-${rand}`
}

export function buildChannelLabelMap(
  catalog: readonly ChannelCatalogEntry[] | undefined,
): Map<string, string> {
  const map = new Map<string, string>()
  for (const entry of FALLBACK_CHANNEL_CATALOG) {
    map.set(entry.id, entry.name)
  }
  if (catalog) {
    for (const entry of catalog) {
      map.set(entry.id, entry.name.trim() || entry.shortName.trim() || entry.id)
    }
  }
  return map
}

export function resolveChannelDisplayName(
  channelId: string,
  channelLabelMap: ReadonlyMap<string, string>,
): string {
  const mapped = channelLabelMap.get(channelId)
  if (mapped) return mapped
  if (channelId === 'chatgpt' || channelId === 'vivify' || channelId === 'igly') {
    return formatChannelLabel(channelId as AccountChannel)
  }
  return channelId
}

/**
 * 渠道三态解析（严禁混淆 null 与 []）：
 * - null -> 'all'（全部保留渠道）
 * - [] -> 'legacy_none'（历史零授权，原授权渠道均已下线）
 * - 非空数组 -> 'selected'（限定指定渠道）
 */
export function resolveChannelMode(
  allowedChannels: readonly string[] | null | undefined,
): KeyChannelMode {
  if (allowedChannels === null || allowedChannels === undefined) {
    return 'all'
  }
  if (allowedChannels.length === 0) {
    return 'legacy_none'
  }
  return 'selected'
}

/**
 * 将后端 allowed_routes（null / [] / ['web'] / ['codex'] / ['web','codex']）归一为独立三选态。
 */
export function normalizeRouteMode(
  allowedRoutes: readonly ApiKeyRouteId[] | null | undefined,
): KeyRouteMode {
  if (!allowedRoutes || allowedRoutes.length === 0) return 'auto'
  const set = new Set(allowedRoutes)
  const hasWeb = set.has('web')
  const hasCodex = set.has('codex')
  if (hasWeb && !hasCodex) return 'web'
  if (hasCodex && !hasWeb) return 'codex'
  return 'auto'
}

export function routeModeToWire(mode: KeyRouteMode): ApiKeyRouteId[] | null {
  if (mode === 'web') return ['web']
  if (mode === 'codex') return ['codex']
  return null
}

export function normalizeChannelSelection(channels: readonly string[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of channels) {
    const trimmed = raw.trim().toLowerCase()
    if (!trimmed || seen.has(trimmed)) continue
    seen.add(trimmed)
    out.push(trimmed)
  }
  return out
}

export function areChannelSelectionsEqual(
  a: readonly string[] | null | undefined,
  b: readonly string[] | null | undefined,
): boolean {
  if (a === null || a === undefined) {
    return b === null || b === undefined
  }
  if (b === null || b === undefined) {
    return false
  }
  const left = normalizeChannelSelection(a).sort()
  const right = normalizeChannelSelection(b).sort()
  if (left.length !== right.length) return false
  for (let idx = 0; idx < left.length; idx += 1) {
    if (left[idx] !== right[idx]) return false
  }
  return true
}

export function isChatgptAllowedByDraft(
  draft: Pick<KeyFormDraft, 'channelMode' | 'selectedChannels'>,
): boolean {
  if (draft.channelMode === 'all') return true
  if (draft.channelMode === 'selected') {
    return normalizeChannelSelection(draft.selectedChannels).includes('chatgpt')
  }
  return false
}

export function isChatgptAllowedByRecord(
  item: Pick<ApiKeyRecord, 'allowedChannels'>,
): boolean {
  if (item.allowedChannels === null) return true
  return item.allowedChannels.includes('chatgpt')
}

export function createInitialKeyDraft(
  item?: ApiKeyRecord | null,
): KeyFormDraft {
  if (!item) {
    return {
      name: '',
      enabled: true,
      channelMode: 'all',
      selectedChannels: [],
      routeMode: 'auto',
      ipAllowText: '',
      ipDenyText: '',
    }
  }
  const channelMode = resolveChannelMode(item.allowedChannels)
  return {
    name: item.name,
    enabled: item.enabled,
    channelMode,
    selectedChannels:
      channelMode === 'selected' && item.allowedChannels
        ? normalizeChannelSelection(item.allowedChannels)
        : [],
    routeMode: normalizeRouteMode(item.allowedRoutes),
    ipAllowText: formatIpListToText(item.ipAllow),
    ipDenyText: formatIpListToText(item.ipDeny),
  }
}

export function isKeyDraftDirty(
  draft: KeyFormDraft,
  baseline: KeyFormDraft,
): boolean {
  if (draft.name !== baseline.name) return true
  if (draft.enabled !== baseline.enabled) return true
  if (draft.channelMode !== baseline.channelMode) return true
  if (
    draft.channelMode === 'selected' &&
    !areChannelSelectionsEqual(draft.selectedChannels, baseline.selectedChannels)
  ) {
    return true
  }
  if (
    isChatgptAllowedByDraft(draft) &&
    draft.routeMode !== baseline.routeMode
  ) {
    return true
  }
  if (
    normalizeIpTextareaForCompare(draft.ipAllowText) !==
    normalizeIpTextareaForCompare(baseline.ipAllowText)
  ) {
    return true
  }
  if (
    normalizeIpTextareaForCompare(draft.ipDenyText) !==
    normalizeIpTextareaForCompare(baseline.ipDenyText)
  ) {
    return true
  }
  return false
}

export function validateKeyFormDraft(
  draft: KeyFormDraft,
  mode: 'create' | 'edit',
): KeyFormValidationResult {
  const trimmedName = draft.name.trim()
  const nameError = trimmedName.length === 0 ? '密钥名称不能为空。' : null

  const normalizedChannels = normalizeChannelSelection(draft.selectedChannels)
  let channelsError: string | null = null
  if (mode === 'create' && draft.channelMode === 'legacy_none') {
    channelsError = '新建密钥不支持历史零授权，请选择“全部渠道”或指定至少一个渠道。'
  } else if (
    draft.channelMode === 'selected' &&
    normalizedChannels.length === 0
  ) {
    channelsError =
      '请至少选择一个允许渠道，或切换为“全部渠道”（禁止以空勾选提交）。'
  }

  const allowParsed = parseAndValidateIpListText(draft.ipAllowText, '允许名单')
  const denyParsed = parseAndValidateIpListText(draft.ipDenyText, '拒绝名单')

  const valid =
    nameError === null &&
    channelsError === null &&
    allowParsed.valid &&
    denyParsed.valid

  return {
    valid,
    trimmedName,
    normalizedChannels,
    ipAllowEntries: allowParsed.entries,
    ipDenyEntries: denyParsed.entries,
    nameError,
    channelsError,
    ipAllowErrors: allowParsed.errors,
    ipDenyErrors: denyParsed.errors,
  }
}

export function buildApiKeyCreateInput(
  draft: KeyFormDraft,
  expectedGeneration: number,
  idempotencyKey: string,
): { validation: KeyFormValidationResult; input: ApiKeyCreateInput | null } {
  const validation = validateKeyFormDraft(draft, 'create')
  if (!validation.valid) {
    return { validation, input: null }
  }

  const allowedChannels: string[] | null =
    draft.channelMode === 'all' ? null : validation.normalizedChannels
  const chatgptAllowed =
    allowedChannels === null || allowedChannels.includes('chatgpt')
  const allowedRoutes = chatgptAllowed ? routeModeToWire(draft.routeMode) : null

  return {
    validation,
    input: {
      name: validation.trimmedName,
      enabled: draft.enabled,
      allowedChannels,
      allowedRoutes,
      ipAllow: validation.ipAllowEntries,
      ipDeny: validation.ipDenyEntries,
      expectedGeneration,
      idempotencyKey,
    },
  }
}

/**
 * 严格生成仅包含用户主动变更字段的 PATCH 负载：
 * - 未触碰字段全部省略；
 * - 历史零授权（[]）未被修改时省略 allowedChannels 及未触碰的 allowedRoutes；
 * - 若显式移除了 chatgpt 且旧记录存在非空 allowedRoutes，显式发送 allowedRoutes: null 清空失效线路；
 * - 清空原非空 IP 名单时显式发送 []，未改动时省略。
 */
export function buildApiKeyUpdateDiff(
  draft: KeyFormDraft,
  baseItem: ApiKeyRecord,
): KeyPatchDiffResult {
  const validation = validateKeyFormDraft(draft, 'edit')
  const patchFields: ApiKeyPatchFields = {}
  const editedFields: EditableKeyField[] = []

  if (!validation.valid) {
    return { validation, patchFields, editedFields }
  }

  if (validation.trimmedName !== baseItem.name) {
    patchFields.name = validation.trimmedName
    editedFields.push('name')
  }

  if (draft.enabled !== baseItem.enabled) {
    patchFields.enabled = draft.enabled
    editedFields.push('enabled')
  }

  const baseChannelMode = resolveChannelMode(baseItem.allowedChannels)
  const channelsTouchedFromLegacy =
    baseChannelMode === 'legacy_none' && draft.channelMode !== 'legacy_none'

  let channelsChanged = false
  if (baseChannelMode === 'legacy_none' && draft.channelMode === 'legacy_none') {
    channelsChanged = false
  } else {
    const desiredChannels: string[] | null =
      draft.channelMode === 'all' ? null : validation.normalizedChannels
    if (
      channelsTouchedFromLegacy ||
      !areChannelSelectionsEqual(desiredChannels, baseItem.allowedChannels)
    ) {
      patchFields.allowedChannels = desiredChannels
      editedFields.push('allowedChannels')
      channelsChanged = true
    }
  }

  const chatgptAllowedInDraft = isChatgptAllowedByDraft(draft)
  const baseRouteMode = normalizeRouteMode(baseItem.allowedRoutes)

  if (draft.channelMode === 'legacy_none') {
    // 历史零授权未改动，绝不附带未触碰的线路字段
  } else if (!chatgptAllowedInDraft) {
    const baseHadRoutes =
      baseItem.allowedRoutes !== null && baseItem.allowedRoutes.length > 0
    if (channelsChanged && baseHadRoutes) {
      patchFields.allowedRoutes = null
      editedFields.push('allowedRoutes')
    }
  } else if (draft.routeMode !== baseRouteMode) {
    patchFields.allowedRoutes = routeModeToWire(draft.routeMode)
    editedFields.push('allowedRoutes')
  }

  if (!areIpListsEqual(validation.ipAllowEntries, baseItem.ipAllow)) {
    patchFields.ipAllow = validation.ipAllowEntries
    editedFields.push('ipAllow')
  }

  if (!areIpListsEqual(validation.ipDenyEntries, baseItem.ipDeny)) {
    patchFields.ipDeny = validation.ipDenyEntries
    editedFields.push('ipDeny')
  }

  return { validation, patchFields, editedFields }
}

/**
 * 409 版本冲突重提时，仅保留用户原本主动修改的字段，绝不回写未触碰字段覆盖他人变更。
 */
export function buildReapplyPatchForLatest(
  originalPatch: ApiKeyPatchFields,
  latestItem: ApiKeyRecord,
): ApiKeyPatchFields {
  const next: ApiKeyPatchFields = {}

  if (
    originalPatch.name !== undefined &&
    originalPatch.name !== latestItem.name
  ) {
    next.name = originalPatch.name
  }

  if (
    originalPatch.enabled !== undefined &&
    originalPatch.enabled !== latestItem.enabled
  ) {
    next.enabled = originalPatch.enabled
  }

  if (originalPatch.allowedChannels !== undefined) {
    if (
      !areChannelSelectionsEqual(
        originalPatch.allowedChannels,
        latestItem.allowedChannels,
      )
    ) {
      next.allowedChannels =
        originalPatch.allowedChannels === null
          ? null
          : [...originalPatch.allowedChannels]
    }
  }

  const chatgptRemovedByUser =
    originalPatch.allowedChannels !== undefined &&
    originalPatch.allowedChannels !== null &&
    !originalPatch.allowedChannels.includes('chatgpt')

  if (originalPatch.allowedRoutes !== undefined) {
    const desiredMode = normalizeRouteMode(originalPatch.allowedRoutes)
    const latestMode = normalizeRouteMode(latestItem.allowedRoutes)
    if (desiredMode !== latestMode) {
      next.allowedRoutes =
        originalPatch.allowedRoutes === null
          ? null
          : [...originalPatch.allowedRoutes]
    }
  } else if (
    chatgptRemovedByUser &&
    latestItem.allowedRoutes !== null &&
    latestItem.allowedRoutes.length > 0
  ) {
    // 他人可能刚为该密钥设置了 ChatGPT 线路，而当前管理员主动移除了 ChatGPT 授权，需同步清理失效线路
    next.allowedRoutes = null
  }

  if (
    originalPatch.ipAllow !== undefined &&
    !areIpListsEqual(originalPatch.ipAllow, latestItem.ipAllow)
  ) {
    next.ipAllow = [...originalPatch.ipAllow]
  }

  if (
    originalPatch.ipDeny !== undefined &&
    !areIpListsEqual(originalPatch.ipDeny, latestItem.ipDeny)
  ) {
    next.ipDeny = [...originalPatch.ipDeny]
  }

  return next
}

export function formatChannelsDisplay(
  allowedChannels: readonly string[] | null,
  channelLabelMap: ReadonlyMap<string, string>,
): string {
  if (allowedChannels === null) return '全部渠道'
  if (allowedChannels.length === 0) return '历史零授权（不可调用）'
  return allowedChannels
    .map((id) => resolveChannelDisplayName(id, channelLabelMap))
    .join('、')
}

export function formatRouteModeLabel(mode: KeyRouteMode): string {
  switch (mode) {
    case 'web':
      return '仅 Web'
    case 'codex':
      return '仅 Codex'
    default:
      return '自动分流'
  }
}

export function formatRoutesDisplay(
  allowedChannels: readonly string[] | null,
  allowedRoutes: readonly ApiKeyRouteId[] | null,
): string {
  const mode = resolveChannelMode(allowedChannels)
  if (mode === 'legacy_none') return '不适用（历史零授权）'
  if (allowedChannels !== null && !allowedChannels.includes('chatgpt')) {
    return '不适用（未授权 ChatGPT）'
  }
  return formatRouteModeLabel(normalizeRouteMode(allowedRoutes))
}

export function formatIpListForDiff(entries: readonly string[]): string {
  if (entries.length === 0) return '（未配置）'
  if (entries.length <= 3) return entries.join(', ')
  return `${entries.slice(0, 3).join(', ')} 等 ${entries.length} 条`
}

export function formatIpSummary(
  ipAllow: readonly string[],
  ipDeny: readonly string[],
): string {
  if (ipAllow.length === 0 && ipDeny.length === 0) {
    return '未配置单钥限制'
  }
  const parts: string[] = []
  if (ipAllow.length > 0) parts.push(`允许 ${ipAllow.length}`)
  if (ipDeny.length > 0) parts.push(`拒绝 ${ipDeny.length}`)
  return parts.join(' · ')
}

export function isAllZeroUsageSummary(
  summary: ApiKeyUsageSummary | null | undefined,
): boolean {
  if (!summary) return true
  return (
    summary.totalCalls === 0 &&
    summary.successCalls === 0 &&
    summary.failedCalls === 0
  )
}

/**
 * 写操作响应中后端若因统计表暂不可用而回填全零 usage_summary，
 * 在后续只读 GET /api/keys 回读完成前保留既有缓存中的非零历史累计统计，
 * 防止回读失败时页面将已有密钥的历史用量误覆写为 0 次。
 */
export function mergeApiKeyUsageFromPrevious(
  nextItems: readonly ApiKeyRecord[],
  previousItems: readonly ApiKeyRecord[] | undefined,
): ApiKeyRecord[] {
  if (!previousItems || previousItems.length === 0) {
    return nextItems.map((item) => item)
  }
  const previousNonZeroById = new Map<string, ApiKeyUsageSummary>()
  for (const prev of previousItems) {
    if (!isAllZeroUsageSummary(prev.usageSummary)) {
      previousNonZeroById.set(prev.id, prev.usageSummary)
    }
  }
  if (previousNonZeroById.size === 0) {
    return nextItems.map((item) => item)
  }
  return nextItems.map((item) => {
    if (!isAllZeroUsageSummary(item.usageSummary)) {
      return item
    }
    const prevUsage = previousNonZeroById.get(item.id)
    if (!prevUsage) {
      return item
    }
    return {
      ...item,
      usageSummary: { ...prevUsage },
    }
  })
}

export function buildConflictDiffRows(
  baseItem: ApiKeyRecord,
  latestItem: ApiKeyRecord,
  originalPatch: ApiKeyPatchFields,
  channelLabelMap: ReadonlyMap<string, string>,
  precomputedReapplyPatch?: ApiKeyPatchFields,
): KeyFieldDiffRow[] {
  const reapplyPatch =
    precomputedReapplyPatch ??
    buildReapplyPatchForLatest(originalPatch, latestItem)
  const effectiveChannelsForRoutePreview =
    originalPatch.allowedChannels !== undefined
      ? originalPatch.allowedChannels
      : latestItem.allowedChannels
  const effectiveRoutePatch =
    reapplyPatch.allowedRoutes !== undefined
      ? reapplyPatch.allowedRoutes
      : originalPatch.allowedRoutes
  const routeEditedByUser = effectiveRoutePatch !== undefined
  const routeClearedByRemovingChatgpt =
    effectiveRoutePatch === null &&
    effectiveChannelsForRoutePreview !== null &&
    !effectiveChannelsForRoutePreview.includes('chatgpt')
  const routePendingText = !routeEditedByUser
    ? null
    : routeClearedByRemovingChatgpt
      ? '自动分流（清空线路限制，因已移除 ChatGPT）'
      : formatRoutesDisplay(
          effectiveChannelsForRoutePreview,
          effectiveRoutePatch,
        )

  const rows: KeyFieldDiffRow[] = [
    {
      field: 'name',
      label: '密钥名称',
      baselineText: baseItem.name,
      serverLatestText: latestItem.name,
      userPendingText:
        originalPatch.name !== undefined ? originalPatch.name : null,
      changedByOther: baseItem.name !== latestItem.name,
      editedByUser: originalPatch.name !== undefined,
    },
    {
      field: 'enabled',
      label: '启用状态',
      baselineText: baseItem.enabled ? '已启用' : '已禁用',
      serverLatestText: latestItem.enabled ? '已启用' : '已禁用',
      userPendingText:
        originalPatch.enabled !== undefined
          ? originalPatch.enabled
            ? '已启用'
            : '已禁用'
          : null,
      changedByOther: baseItem.enabled !== latestItem.enabled,
      editedByUser: originalPatch.enabled !== undefined,
    },
    {
      field: 'allowedChannels',
      label: '允许渠道',
      baselineText: formatChannelsDisplay(
        baseItem.allowedChannels,
        channelLabelMap,
      ),
      serverLatestText: formatChannelsDisplay(
        latestItem.allowedChannels,
        channelLabelMap,
      ),
      userPendingText:
        originalPatch.allowedChannels !== undefined
          ? formatChannelsDisplay(
              originalPatch.allowedChannels,
              channelLabelMap,
            )
          : null,
      changedByOther: !areChannelSelectionsEqual(
        baseItem.allowedChannels,
        latestItem.allowedChannels,
      ),
      editedByUser: originalPatch.allowedChannels !== undefined,
    },
    {
      field: 'allowedRoutes',
      label: 'ChatGPT 线路',
      baselineText: formatRoutesDisplay(
        baseItem.allowedChannels,
        baseItem.allowedRoutes,
      ),
      serverLatestText: formatRoutesDisplay(
        latestItem.allowedChannels,
        latestItem.allowedRoutes,
      ),
      userPendingText: routePendingText,
      changedByOther:
        normalizeRouteMode(baseItem.allowedRoutes) !==
        normalizeRouteMode(latestItem.allowedRoutes),
      editedByUser: routeEditedByUser,
    },
    {
      field: 'ipAllow',
      label: 'IP 允许名单',
      baselineText: formatIpListForDiff(baseItem.ipAllow),
      serverLatestText: formatIpListForDiff(latestItem.ipAllow),
      userPendingText:
        originalPatch.ipAllow !== undefined
          ? formatIpListForDiff(originalPatch.ipAllow)
          : null,
      changedByOther: !areIpListsEqual(baseItem.ipAllow, latestItem.ipAllow),
      editedByUser: originalPatch.ipAllow !== undefined,
    },
    {
      field: 'ipDeny',
      label: 'IP 拒绝名单',
      baselineText: formatIpListForDiff(baseItem.ipDeny),
      serverLatestText: formatIpListForDiff(latestItem.ipDeny),
      userPendingText:
        originalPatch.ipDeny !== undefined
          ? formatIpListForDiff(originalPatch.ipDeny)
          : null,
      changedByOther: !areIpListsEqual(baseItem.ipDeny, latestItem.ipDeny),
      editedByUser: originalPatch.ipDeny !== undefined,
    },
  ]

  return rows
}

export function filterApiKeys(
  items: readonly ApiKeyRecord[],
  statusFilter: KeysStatusFilter,
  searchKeyword: string,
  channelLabelMap: ReadonlyMap<string, string>,
): ApiKeyRecord[] {
  const keyword = searchKeyword.trim().toLowerCase()
  return items.filter((item) => {
    if (statusFilter === 'enabled' && !item.enabled) return false
    if (statusFilter === 'disabled' && item.enabled) return false
    if (!keyword) return true

    const tokens: string[] = [item.name, item.keyPrefix, item.id]
    if (item.allowedChannels === null) {
      tokens.push('全部渠道', 'all')
    } else if (item.allowedChannels.length === 0) {
      tokens.push('历史零授权', '零授权')
    } else {
      for (const ch of item.allowedChannels) {
        tokens.push(ch, resolveChannelDisplayName(ch, channelLabelMap))
      }
    }

    if (isChatgptAllowedByRecord(item)) {
      const routeMode = normalizeRouteMode(item.allowedRoutes)
      tokens.push(routeMode, formatRouteModeLabel(routeMode))
      if (item.allowedRoutes) {
        tokens.push(...item.allowedRoutes)
      }
    }

    if (item.ipAllow.length > 0) tokens.push(...item.ipAllow)
    if (item.ipDeny.length > 0) tokens.push(...item.ipDeny)

    return tokens.some((token) => token.toLowerCase().includes(keyword))
  })
}

export function sliceApiKeysPage(
  filteredItems: readonly ApiKeyRecord[],
  page: number,
  pageSize: number,
): {
  pageItems: ApiKeyRecord[]
  total: number
  totalPages: number
  currentPage: number
} {
  const total = filteredItems.length
  const totalPages = Math.max(1, Math.ceil(total / Math.max(1, pageSize)))
  const currentPage = Math.min(Math.max(1, Math.trunc(page)), totalPages)
  const start = (currentPage - 1) * pageSize
  return {
    pageItems: filteredItems.slice(start, start + pageSize),
    total,
    totalPages,
    currentPage,
  }
}

export function resolveSafeKeyReadErrorMessage(error: unknown): string {
  const fallback = '未能读取应用密钥列表，请稍后重试。'
  if (error instanceof ConsoleServiceError) {
    const msg = error.message.trim()
    if (msg && !looksLikeCredentialString(msg)) {
      return maskEmbeddedCredentials(msg)
    }
    return fallback
  }
  if (error instanceof Error) {
    const msg = error.message.trim()
    if (msg && !looksLikeCredentialString(msg)) {
      return maskEmbeddedCredentials(msg)
    }
  }
  return fallback
}

export function classifyKeyWriteError(
  error: unknown,
  fallback: string,
): ClassifiedKeyWriteError {
  if (error instanceof ConsoleServiceError) {
    if (error.outcomeUnknown || error.kind === 'network_unknown') {
      return {
        kind: 'outcome_unknown',
        message:
          '请求超时、网络中断或响应异常，无法确认操作是否已在服务端生效。为防止重复签发或误轮换，已禁止自动重放；请先刷新密钥列表核验实际状态。',
        conflictGeneration: null,
      }
    }

    const code = (error.code ?? '').trim().toLowerCase()
    if (code === 'generation_conflict') {
      return {
        kind: 'generation_conflict',
        message:
          '密钥列表版本已变更（409 generation_conflict），已保留您的输入草稿，请核对最新内容后再决定是否重提。',
        conflictGeneration: isValidGeneration(error.conflictGeneration)
          ? error.conflictGeneration
          : null,
      }
    }
    if (code === 'idempotency_conflict') {
      return {
        kind: 'idempotency_conflict',
        message:
          '幂等键冲突（409 idempotency_conflict）：同一幂等键已被不同请求参数占用。系统不会自动更换幂等键重发，请刷新核对当前状态后再操作。',
        conflictGeneration: null,
      }
    }
    if (code === 'secret_replay_unavailable') {
      return {
        kind: 'secret_replay_unavailable',
        message:
          '该请求已提交处理，但一次性明文密钥仅在首次成功响应中返回、不可重放。已刷新列表供您核对；如未保存原密钥，请另行确认发起轮换。',
        conflictGeneration: isValidGeneration(error.conflictGeneration)
          ? error.conflictGeneration
          : null,
      }
    }
    if (error.status === 404 || code === 'not_found') {
      return {
        kind: 'not_found',
        message: '目标密钥不存在或已被删除，请刷新列表核对最新状态。',
        conflictGeneration: null,
      }
    }
    if (
      error.status === 400 ||
      error.kind === 'validation' ||
      code === 'validation_error' ||
      code === 'invalid_request'
    ) {
      const msg = error.message.trim()
      return {
        kind: 'validation',
        message:
          msg && !looksLikeCredentialString(msg)
            ? maskEmbeddedCredentials(msg)
            : '提交参数未通过校验，请核对名称、渠道授权与 IP 名单格式后重试。',
        conflictGeneration: null,
      }
    }

    const msg = error.message.trim()
    return {
      kind: 'other',
      message:
        msg && !looksLikeCredentialString(msg)
          ? maskEmbeddedCredentials(msg)
          : fallback,
      conflictGeneration: null,
    }
  }

  if (error instanceof Error) {
    const msg = error.message.trim()
    if (msg && !looksLikeCredentialString(msg)) {
      return {
        kind: 'other',
        message: maskEmbeddedCredentials(msg),
        conflictGeneration: null,
      }
    }
  }

  return {
    kind: 'other',
    message: fallback,
    conflictGeneration: null,
  }
}

function escapeSelectorAttr(value: string): string {
  if (typeof CSS !== 'undefined' && typeof CSS.escape === 'function') {
    return CSS.escape(value)
  }
  return value.replace(/["\\]/g, '\\$&')
}

function isElementFocusable(el: HTMLElement): boolean {
  if (!el.isConnected) return false
  if (
    el.hasAttribute('disabled') ||
    el.getAttribute('aria-disabled') === 'true'
  ) {
    return false
  }
  if (
    el.hidden ||
    el.closest('[hidden]') ||
    el.getAttribute('aria-hidden') === 'true'
  ) {
    return false
  }
  if (
    typeof window !== 'undefined' &&
    typeof window.getComputedStyle === 'function'
  ) {
    const style = window.getComputedStyle(el)
    if (style.display === 'none' || style.visibility === 'hidden') {
      return false
    }
  }
  return true
}

export function restoreKeyOverlayFocus(
  targetKeyId: string | null,
  preferredElementId?: string,
): void {
  if (targetKeyId) {
    const trigger = document.querySelector<HTMLElement>(
      `[data-key-trigger="${escapeSelectorAttr(targetKeyId)}"]`,
    )
    if (trigger && isElementFocusable(trigger)) {
      trigger.focus({ preventScroll: true })
      trigger.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
      return
    }
  }
  if (preferredElementId) {
    const preferred = document.getElementById(preferredElementId)
    if (preferred && isElementFocusable(preferred)) {
      preferred.focus({ preventScroll: true })
      return
    }
  }
  document.getElementById('console-page-heading')?.focus()
}

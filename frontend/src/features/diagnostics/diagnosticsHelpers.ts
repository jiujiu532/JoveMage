import { toConsoleErrorInfo } from '@/api/http'
import type {
  AccountRouteLine,
  ChannelCatalogEntry,
  ChannelCatalogSnapshot,
  ConsoleErrorInfo,
  ModelCatalogLineItem,
  ModelCatalogLineStatus,
  ModelCatalogSnapshot,
  PendingVerificationSource,
} from '@/contracts/console'
import { isDiagnosticChannelEditSupported } from '@/lib/diagnosticValidation'
import {
  formatChannelLabel,
  formatRouteLineLabel,
  formatUtc8DateTime,
} from '@/lib/formatters'
import { isSafeInlineImageDataUrl } from '@/lib/mediaPaths'
import type { AccountChannel } from '@/lib/routes'

export type DebugActiveTab = 'diagnose' | 'pending'

export const DEBUG_TAB_PAGE_TITLES: Record<DebugActiveTab, string> = {
  diagnose: '单图检测',
  pending: '待核验',
}

/** Radix Select 禁用空串 value，采用受控哨兵表示未显式指定该可选参数 */
export const OPTIONAL_SELECT_DEFAULT = '__default__'

export const DIAGNOSTIC_SIZE_OPTIONS = [
  { value: OPTIONAL_SELECT_DEFAULT, label: '模型默认' },
  { value: '1024x1024', label: '1024×1024 方图' },
  { value: '1024x1536', label: '1024×1536 竖图' },
  { value: '1536x1024', label: '1536×1024 横图' },
  { value: 'auto', label: '自动' },
] as const

export const DIAGNOSTIC_QUALITY_OPTIONS = [
  { value: OPTIONAL_SELECT_DEFAULT, label: '模型默认' },
  { value: 'low', label: '低' },
  { value: 'medium', label: '中' },
  { value: 'high', label: '高' },
  { value: 'auto', label: '自动' },
] as const

export const DIAGNOSTIC_RESPONSE_FORMAT_OPTIONS = [
  { value: 'b64_json', label: '内联 Base64' },
  { value: 'url', label: '私有图片 URL' },
] as const

export const PENDING_CHANNEL_FILTER_OPTIONS = [
  { value: 'all', label: '全部渠道' },
  { value: 'chatgpt', label: 'ChatGPT' },
  { value: 'vivify', label: 'Vivify' },
  { value: 'igly', label: 'igly' },
] as const

export const PENDING_REASON_MAX_LENGTH = 500

export interface DiagnosticLocalFileItem {
  readonly localId: string
  readonly file: File
  readonly previewUrl: string | null
  readonly width: number | null
  readonly height: number | null
  readonly probing: boolean
  readonly decodeError: string | null
}

export interface DiagnosticChannelGroup {
  readonly channelId: AccountChannel
  readonly label: string
  readonly enabled: boolean
  readonly supportsEdit: boolean
  readonly models: readonly string[]
  readonly lines: readonly ModelCatalogLineItem[]
  readonly hasReadyLine: boolean
}

export interface DiagnosticCatalogView {
  readonly lines: readonly ModelCatalogLineItem[]
  readonly channels: readonly DiagnosticChannelGroup[]
  readonly runtimeImageModels: ReadonlySet<string>
  readonly sourceKind: 'runtime' | 'empty'
  readonly hasAnyAvailableModel: boolean
}

export interface DiagnosticSelectionCheck {
  readonly valid: boolean
  readonly reason: string | null
}

export type DiagnosticFailureCategory =
  | 'verification_pending_code'
  | 'local_timeout_or_network'
  | 'rate_limited'
  | 'maintenance'
  | 'rejected'

export interface DiagnosticFailureState {
  readonly category: DiagnosticFailureCategory
  readonly info: ConsoleErrorInfo
  readonly localAbortNotice?: string | null
}

export interface LocalImageProbeResult {
  readonly width: number | null
  readonly height: number | null
  readonly decodeError: string | null
}

const CANONICAL_CHANNELS: readonly AccountChannel[] = [
  'chatgpt',
  'vivify',
  'igly',
]

const LINE_ORDER: readonly AccountRouteLine[] = [
  'web',
  'codex',
  'vivify',
  'igly',
]

export function lineStatusLabel(status: ModelCatalogLineStatus): string {
  switch (status) {
    case 'ready':
      return '就绪'
    case 'unconfigured':
      return '未配置'
    case 'unavailable':
      return '暂不可用'
    case 'disabled':
      return '已禁用'
  }
}

export function lineStatusBadgeVariant(
  status: ModelCatalogLineStatus,
): 'normal' | 'neutral' | 'limited' | 'disabled' {
  switch (status) {
    case 'ready':
      return 'normal'
    case 'unconfigured':
      return 'neutral'
    case 'unavailable':
      return 'limited'
    case 'disabled':
      return 'disabled'
  }
}

export function formatCatalogLineTitle(line: ModelCatalogLineItem): string {
  if (line.channelId === 'chatgpt') {
    return `ChatGPT · ${formatRouteLineLabel(line.lineId)}`
  }
  return formatChannelLabel(line.channelId)
}

/** 紧凑 2×2 速选格短名，确保 390px 手机端两条 ChatGPT 线路清晰区分不撞脸 */
export function formatCatalogLineShortTitle(
  line: ModelCatalogLineItem,
): string {
  if (line.channelId === 'chatgpt') {
    return `ChatGPT ${formatRouteLineLabel(line.lineId)}`
  }
  return formatChannelLabel(line.channelId)
}

export function formatLineDisplayName(
  channelId: string,
  lineId: string,
): string {
  const ch = channelId.trim().toLowerCase()
  const ln = lineId.trim().toLowerCase()
  if (ch === 'chatgpt' && (ln === 'web' || ln === 'codex')) {
    return `ChatGPT / ${ln === 'web' ? 'Web' : 'Codex'}`
  }
  if (ch === 'vivify') return 'Vivify'
  if (ch === 'igly') return 'igly'
  if (ch && ln && ch !== ln) return `${ch} / ${ln}`
  return ln || ch || '—'
}

/**
 * 严格基于实时 `/api/model-catalog` 与 `/api/channels` 构建调试中心渠道与模型视图。
 * 绝不回落至硬编码静态 17 模型列表。
 */
export function buildDiagnosticCatalogView(
  modelCatalog: ModelCatalogSnapshot | null | undefined,
  channelCatalog: ChannelCatalogSnapshot | null | undefined,
): DiagnosticCatalogView {
  if (!modelCatalog) {
    return {
      lines: [],
      channels: [],
      runtimeImageModels: new Set<string>(),
      sourceKind: 'empty',
      hasAnyAvailableModel: false,
    }
  }

  const channelMap = new Map<AccountChannel, ChannelCatalogEntry>()
  for (const entry of channelCatalog?.channels ?? []) {
    channelMap.set(entry.id, entry)
  }

  const runtimeImageModels = new Set<string>()
  for (const m of modelCatalog.imageModels) {
    const clean = m.trim()
    if (clean) runtimeImageModels.add(clean)
  }

  const sortedLines = [...modelCatalog.lines].sort((a, b) => {
    const idxA = LINE_ORDER.indexOf(a.lineId)
    const idxB = LINE_ORDER.indexOf(b.lineId)
    return (idxA === -1 ? 99 : idxA) - (idxB === -1 ? 99 : idxB)
  })

  const channels: DiagnosticChannelGroup[] = []
  for (const channelId of CANONICAL_CHANNELS) {
    const chLines = sortedLines.filter((line) => line.channelId === channelId)
    const chMeta = channelMap.get(channelId)
    if (chLines.length === 0 && !chMeta) continue

    const enabledByCatalog = chMeta ? chMeta.enabled : true
    const enabledByLines =
      chLines.length > 0
        ? chLines.some((line) => line.enabled && line.status !== 'disabled')
        : enabledByCatalog
    const enabled = enabledByCatalog && enabledByLines

    const seenModels = new Set<string>()
    const models: string[] = []
    for (const line of chLines) {
      if (!line.enabled || line.status === 'disabled') continue
      for (const rawModel of line.models) {
        const clean = rawModel.trim()
        if (!clean || seenModels.has(clean)) continue
        // 若服务端明确提供非空 runtime imageModels，仅收录其中实时可调度的模型；
        // 若 runtime imageModels 为空（例如所有线路未配置账号），不强行将其视为可提交模型
        if (runtimeImageModels.size > 0 && !runtimeImageModels.has(clean)) {
          continue
        }
        seenModels.add(clean)
        models.push(clean)
      }
    }

    const supportsEdit =
      isDiagnosticChannelEditSupported(channelId) &&
      chLines.some(
        (line) =>
          line.enabled && line.status !== 'disabled' && line.supportsEdit,
      )

    const hasReadyLine = chLines.some(
      (line) => line.enabled && line.status === 'ready',
    )

    channels.push({
      channelId,
      label: chMeta?.name?.trim() || formatChannelLabel(channelId),
      enabled,
      supportsEdit,
      models: enabled && runtimeImageModels.size > 0 ? models : [],
      lines: chLines,
      hasReadyLine,
    })
  }

  const hasAnyAvailableModel =
    modelCatalog.source.image === 'runtime' &&
    runtimeImageModels.size > 0 &&
    channels.some((ch) => ch.enabled && ch.models.length > 0)

  return {
    lines: sortedLines,
    channels,
    runtimeImageModels,
    sourceKind: modelCatalog.source.image,
    hasAnyAvailableModel,
  }
}

/**
 * 为调试中心选择首个可用的默认（渠道、模型）组合；若无实时可用项则返回空选择。
 */
export function pickDefaultDiagnosticSelection(
  view: DiagnosticCatalogView,
  modelCatalog: ModelCatalogSnapshot | null | undefined,
): { channelId: AccountChannel | ''; model: string } {
  if (!view.hasAnyAvailableModel || !modelCatalog) {
    return { channelId: '', model: '' }
  }

  // 1. 优先匹配 imageModels[0] 所属的已启用渠道（优先含 ready 线路）
  const primaryModel = modelCatalog.imageModels[0]?.trim() ?? ''
  if (primaryModel) {
    const readyMatch = view.channels.find(
      (ch) => ch.enabled && ch.hasReadyLine && ch.models.includes(primaryModel),
    )
    if (readyMatch) {
      return { channelId: readyMatch.channelId, model: primaryModel }
    }
    const enabledMatch = view.channels.find(
      (ch) => ch.enabled && ch.models.includes(primaryModel),
    )
    if (enabledMatch) {
      return { channelId: enabledMatch.channelId, model: primaryModel }
    }
  }

  // 2. 其次取首个 ready 渠道的首个模型
  const readyChannel = view.channels.find(
    (ch) => ch.enabled && ch.hasReadyLine && ch.models.length > 0,
  )
  if (readyChannel && readyChannel.models[0]) {
    return { channelId: readyChannel.channelId, model: readyChannel.models[0] }
  }

  // 3. 再次取任意已启用且含可用模型的渠道
  const anyEnabled = view.channels.find(
    (ch) => ch.enabled && ch.models.length > 0,
  )
  if (anyEnabled && anyEnabled.models[0]) {
    return { channelId: anyEnabled.channelId, model: anyEnabled.models[0] }
  }

  return { channelId: '', model: '' }
}

/**
 * 校验当前选中的渠道与模型是否与最新实时目录完全匹配（拦截过期模型、渠道禁配或目录失败）。
 */
export function checkDiagnosticSelectionAgainstCatalog(params: {
  catalogError: ConsoleErrorInfo | null
  catalogLoaded: boolean
  catalogView: DiagnosticCatalogView
  channelId: AccountChannel | ''
  model: string
}): DiagnosticSelectionCheck {
  if (params.catalogError) {
    return {
      valid: false,
      reason: '实时模型目录加载失败，请先点击「刷新目录」恢复后再发起诊断。',
    }
  }
  if (!params.catalogLoaded) {
    return {
      valid: false,
      reason: '正在读取实时模型目录与渠道能力…',
    }
  }
  if (!params.catalogView.hasAnyAvailableModel) {
    return {
      valid: false,
      reason:
        '当前实时目录暂无可用图片模型（可能尚未启用渠道或未配置可用账号），请检查配置后点击「刷新目录」。',
    }
  }
  if (!params.channelId) {
    return {
      valid: false,
      reason: '请先选择目标诊断渠道。',
    }
  }
  const channelGroup = params.catalogView.channels.find(
    (ch) => ch.channelId === params.channelId,
  )
  if (!channelGroup || !channelGroup.enabled) {
    return {
      valid: false,
      reason: `所选渠道「${formatChannelLabel(params.channelId)}」当前已禁用或不可用，请切换渠道或刷新目录。`,
    }
  }
  const trimmedModel = params.model.trim()
  if (!trimmedModel) {
    return {
      valid: false,
      reason: '请选择目标图片模型。',
    }
  }
  if (!channelGroup.models.includes(trimmedModel)) {
    return {
      valid: false,
      reason: `所选模型「${trimmedModel}」已不在渠道「${channelGroup.label}」的实时可用目录中，请刷新目录并重新选择。`,
    }
  }
  return { valid: true, reason: null }
}

/**
 * 将单图诊断错误投影为白名单脱敏展示状态，严格区分：
 * - 服务端返回的 `verification_pending` 错误码；
 * - 浏览器本地超时 / 断连 / 网关未知（绝不据此断言服务端已挂起或未受理）；
 * - 限流、维护态及其他明确拒绝。
 */
export function classifyDiagnosticFailure(err: unknown): DiagnosticFailureState {
  const info = toConsoleErrorInfo(err)
  if (info.code === 'verification_pending') {
    return { category: 'verification_pending_code', info }
  }
  if (
    info.code === 'request_timeout' ||
    info.code === 'network_error' ||
    info.outcomeUnknown
  ) {
    return { category: 'local_timeout_or_network', info }
  }
  if (info.kind === 'maintenance' || info.code === 'maintenance_mode') {
    return { category: 'maintenance', info }
  }
  if (
    info.kind === 'rate_limited' ||
    info.code === 'rate_limit_exceeded' ||
    info.status === 429
  ) {
    return { category: 'rate_limited', info }
  }
  return { category: 'rejected', info }
}

export function formatElapsedMs(ms: number | null | undefined): string {
  if (typeof ms !== 'number' || !Number.isFinite(ms) || ms < 0) return '—'
  if (ms < 1000) return `${Math.round(ms)} ms`
  return `${(ms / 1000).toFixed(2)} s (${Math.round(ms)} ms)`
}

export function formatFileBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '0 B'
  if (bytes < 1024) return `${Math.trunc(bytes)} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`
  return `${(bytes / (1024 * 1024)).toFixed(2)} MiB`
}

export function formatUnixSecondsUtc8(ts: number | null | undefined): string {
  if (typeof ts !== 'number' || !Number.isFinite(ts) || ts <= 0) return '—'
  const millis = ts > 1_000_000_000_000 ? ts : ts * 1000
  return formatUtc8DateTime(new Date(millis).toISOString(), {
    includeSeconds: true,
  })
}

export function formatPendingSourceLabel(
  source: PendingVerificationSource,
): string {
  return source === 'dedup_fact' ? '防重记录' : '图片任务'
}

export function formatPendingStatusLabel(status: string): string {
  switch (status.trim().toLowerCase()) {
    case 'pending_verification':
      return '待核验'
    case 'failed':
      return '已失败'
    case 'succeeded':
      return '已成功'
    case '':
      return '—'
    default:
      return status
  }
}

export function formatRecoveryStateLabel(state: string): string {
  switch (state.trim().toLowerCase()) {
    case 'manual_required':
    case 'awaiting_manual_verification':
      return '待人工核验'
    case 'recovering':
      return '后台恢复中'
    case 'recovered':
      return '已恢复'
    case 'failed':
      return '恢复失败'
    case 'none':
    case '':
      return ''
    default:
      return state
  }
}

export function buildSafeInlineDataUrlFromBase64(
  rawB64: string | null | undefined,
): string | null {
  if (typeof rawB64 !== 'string') return null
  const trimmed = rawB64.trim()
  if (!trimmed) return null
  const candidate = trimmed.startsWith('data:')
    ? trimmed
    : `data:image/png;base64,${trimmed}`
  return isSafeInlineImageDataUrl(candidate) ? candidate : null
}

function sanitizeDiagnosticFilename(name: string): string {
  let out = ''
  for (const ch of name) {
    const code = ch.charCodeAt(0)
    if (code <= 0x1f || code === 0x7f || '\\/:*?"<>|'.includes(ch)) {
      out += '_'
    } else {
      out += ch
    }
  }
  return out.trim() || 'diagnostic-image.png'
}

/**
 * 触发本地 Base64 内联图片的浏览器下载，下载后延迟释放临时 Object URL。
 */
export function downloadInlineBase64Image(
  safeDataUrl: string,
  filename: string,
): void {
  if (!isSafeInlineImageDataUrl(safeDataUrl)) {
    throw new Error('内联图片数据未通过安全校验，已拒绝下载')
  }
  const commaIdx = safeDataUrl.indexOf(',')
  const header = safeDataUrl.slice(0, commaIdx)
  const payload = safeDataUrl.slice(commaIdx + 1)
  const mimeMatch = /^data:(image\/[a-z0-9.+-]+);base64$/i.exec(header)
  const mime = mimeMatch?.[1] ?? 'image/png'
  const binary = window.atob(payload)
  const bytes = new Uint8Array(binary.length)
  for (let i = 0; i < binary.length; i += 1) {
    bytes[i] = binary.charCodeAt(i)
  }
  const blob = new Blob([bytes], { type: mime })
  const objectUrl = URL.createObjectURL(blob)
  try {
    const anchor = document.createElement('a')
    anchor.href = objectUrl
    anchor.download = sanitizeDiagnosticFilename(filename)
    anchor.rel = 'noopener noreferrer'
    anchor.style.display = 'none'
    document.body.appendChild(anchor)
    anchor.click()
    anchor.remove()
  } finally {
    window.setTimeout(() => {
      try {
        URL.revokeObjectURL(objectUrl)
      } catch {
        // 忽略释放异常
      }
    }, 1000)
  }
}

/**
 * 从 PNG / GIF / WebP / JPEG 原始文件头解析像素宽高（零 DOM 依赖，兼容浏览器与测试沙箱）。
 */
export function parseImageDimensionsFromBytes(
  bytes: Uint8Array,
): { width: number; height: number } | null {
  if (bytes.byteLength < 10) return null
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength)

  // PNG: 89 50 4E 47 0D 0A 1A 0A + IHDR
  if (
    bytes.byteLength >= 24 &&
    bytes[0] === 0x89 &&
    bytes[1] === 0x50 &&
    bytes[2] === 0x4e &&
    bytes[3] === 0x47 &&
    bytes[4] === 0x0d &&
    bytes[5] === 0x0a &&
    bytes[6] === 0x1a &&
    bytes[7] === 0x0a &&
    bytes[12] === 0x49 &&
    bytes[13] === 0x48 &&
    bytes[14] === 0x44 &&
    bytes[15] === 0x52
  ) {
    const width = view.getUint32(16, false)
    const height = view.getUint32(20, false)
    return width > 0 && height > 0 ? { width, height } : null
  }

  // GIF87a / GIF89a
  if (
    bytes.byteLength >= 10 &&
    bytes[0] === 0x47 &&
    bytes[1] === 0x49 &&
    bytes[2] === 0x46 &&
    bytes[3] === 0x38 &&
    (bytes[4] === 0x37 || bytes[4] === 0x39) &&
    bytes[5] === 0x61
  ) {
    const width = view.getUint16(6, true)
    const height = view.getUint16(8, true)
    return width > 0 && height > 0 ? { width, height } : null
  }

  // WebP: RIFF....WEBP
  if (
    bytes.byteLength >= 30 &&
    bytes[0] === 0x52 &&
    bytes[1] === 0x49 &&
    bytes[2] === 0x46 &&
    bytes[3] === 0x46 &&
    bytes[8] === 0x57 &&
    bytes[9] === 0x45 &&
    bytes[10] === 0x42 &&
    bytes[11] === 0x50
  ) {
    const chunk = String.fromCharCode(
      bytes[12] ?? 0,
      bytes[13] ?? 0,
      bytes[14] ?? 0,
      bytes[15] ?? 0,
    )
    if (chunk === 'VP8X' && bytes.byteLength >= 30) {
      const width =
        1 + ((bytes[24] ?? 0) | ((bytes[25] ?? 0) << 8) | ((bytes[26] ?? 0) << 16))
      const height =
        1 + ((bytes[27] ?? 0) | ((bytes[28] ?? 0) << 8) | ((bytes[29] ?? 0) << 16))
      return width > 0 && height > 0 ? { width, height } : null
    }
    if (chunk === 'VP8L' && bytes.byteLength >= 25 && bytes[20] === 0x2f) {
      const b1 = bytes[21] ?? 0
      const b2 = bytes[22] ?? 0
      const b3 = bytes[23] ?? 0
      const b4 = bytes[24] ?? 0
      const width = 1 + (b1 | ((b2 & 0x3f) << 8))
      const height = 1 + (((b2 & 0xc0) >> 6) | (b3 << 2) | ((b4 & 0x0f) << 10))
      return width > 0 && height > 0 ? { width, height } : null
    }
    if (chunk === 'VP8 ' && bytes.byteLength >= 30) {
      const width = view.getUint16(26, true) & 0x3fff
      const height = view.getUint16(28, true) & 0x3fff
      return width > 0 && height > 0 ? { width, height } : null
    }
  }

  // JPEG: FF D8 ... SOF0..SOF15 (排除 DHT/JPG/DAC)
  if (bytes.byteLength >= 4 && bytes[0] === 0xff && bytes[1] === 0xd8) {
    let offset = 2
    while (offset + 4 <= bytes.byteLength) {
      if (bytes[offset] !== 0xff) {
        offset += 1
        continue
      }
      while (offset < bytes.byteLength && bytes[offset] === 0xff) {
        offset += 1
      }
      if (offset >= bytes.byteLength) break
      const marker = bytes[offset] ?? 0
      offset += 1
      if (marker === 0xd9 || marker === 0xda) break
      if (marker === 0x01 || (marker >= 0xd0 && marker <= 0xd7)) continue
      if (offset + 2 > bytes.byteLength) break
      const segmentLength = view.getUint16(offset, false)
      if (segmentLength < 2 || offset + segmentLength > bytes.byteLength) break
      const isSof =
        marker >= 0xc0 &&
        marker <= 0xcf &&
        marker !== 0xc4 &&
        marker !== 0xc8 &&
        marker !== 0xcc
      if (isSof && segmentLength >= 7) {
        const height = view.getUint16(offset + 3, false)
        const width = view.getUint16(offset + 5, false)
        return width > 0 && height > 0 ? { width, height } : null
      }
      offset += segmentLength
    }
  }

  return null
}

/**
 * 读取本地图片像素宽高：
 * 1. 优先在浏览器中使用 `createImageBitmap` 解码并立即 `close()`；
 * 2. 若运行环境未提供 `createImageBitmap`（如测试环境或旧内核），解析 PNG/JPEG/GIF/WebP 真实文件头；
 * 3. 若仍未获得尺寸且具备 `Image` + `URL.createObjectURL`，短暂加载后立即 `revokeObjectURL`。
 */
export async function probeLocalImageDimensions(
  file: File,
): Promise<LocalImageProbeResult> {
  if (file.size <= 0) {
    return { width: null, height: null, decodeError: '文件为空' }
  }

  if (typeof globalThis.createImageBitmap === 'function') {
    try {
      const bitmap = await globalThis.createImageBitmap(file)
      const width = bitmap.width
      const height = bitmap.height
      if (typeof bitmap.close === 'function') {
        bitmap.close()
      }
      if (
        Number.isInteger(width) &&
        width > 0 &&
        Number.isInteger(height) &&
        height > 0
      ) {
        return { width, height, decodeError: null }
      }
      return {
        width: null,
        height: null,
        decodeError: '图片像素尺寸无效',
      }
    } catch {
      return {
        width: null,
        height: null,
        decodeError: '浏览器无法解码该图片，请确认文件未损坏',
      }
    }
  }

  try {
    const buffer =
      typeof file.arrayBuffer === 'function'
        ? await file.arrayBuffer()
        : await new Response(file).arrayBuffer()
    const parsed = parseImageDimensionsFromBytes(new Uint8Array(buffer))
    if (parsed) {
      return { width: parsed.width, height: parsed.height, decodeError: null }
    }
  } catch {
    // 忽略读取异常并尝试下方回退
  }

  const isJsdom =
    typeof navigator !== 'undefined' && /jsdom/i.test(navigator.userAgent ?? '')

  if (
    !isJsdom &&
    typeof Image !== 'undefined' &&
    typeof URL !== 'undefined' &&
    typeof URL.createObjectURL === 'function'
  ) {
    return new Promise<LocalImageProbeResult>((resolve) => {
      const objectUrl = URL.createObjectURL(file)
      const img = new Image()
      const cleanup = () => {
        img.onload = null
        img.onerror = null
        try {
          URL.revokeObjectURL(objectUrl)
        } catch {
          // 忽略释放异常
        }
      }
      img.onload = () => {
        const w = img.naturalWidth
        const h = img.naturalHeight
        cleanup()
        if (w > 0 && h > 0) {
          resolve({ width: w, height: h, decodeError: null })
        } else {
          resolve({
            width: null,
            height: null,
            decodeError: '无法获取有效图片像素尺寸',
          })
        }
      }
      img.onerror = () => {
        cleanup()
        resolve({
          width: null,
          height: null,
          decodeError: '图片无法解码，请确认文件为有效 PNG/JPEG/GIF/WebP',
        })
      }
      img.src = objectUrl
    })
  }

  return {
    width: null,
    height: null,
    decodeError: '无法解析图片像素尺寸，请确认文件为有效 PNG/JPEG/GIF/WebP',
  }
}

export function createSafeLocalPreviewUrl(file: File): string | null {
  if (
    typeof URL === 'undefined' ||
    typeof URL.createObjectURL !== 'function'
  ) {
    return null
  }
  try {
    return URL.createObjectURL(file)
  } catch {
    return null
  }
}

export function revokeSafeLocalPreviewUrl(url: string | null | undefined): void {
  if (
    !url ||
    typeof URL === 'undefined' ||
    typeof URL.revokeObjectURL !== 'function'
  ) {
    return
  }
  try {
    URL.revokeObjectURL(url)
  } catch {
    // 忽略释放异常
  }
}

export async function copyTextToClipboard(text: string): Promise<boolean> {
  if (!text) return false
  if (
    typeof navigator !== 'undefined' &&
    navigator.clipboard &&
    typeof navigator.clipboard.writeText === 'function'
  ) {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch {
      // 回退至 execCommand
    }
  }
  if (typeof document === 'undefined') return false
  try {
    const textarea = document.createElement('textarea')
    textarea.value = text
    textarea.setAttribute('readonly', '')
    textarea.style.position = 'fixed'
    textarea.style.opacity = '0'
    const host =
      (document.activeElement?.closest('[role="dialog"]') as HTMLElement | null) ??
      document.body
    host.appendChild(textarea)
    textarea.select()
    const ok = document.execCommand('copy')
    textarea.value = ''
    textarea.remove()
    return ok
  } catch {
    return false
  }
}

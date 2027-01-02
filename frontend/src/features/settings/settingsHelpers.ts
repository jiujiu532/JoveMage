import { DEFAULT_C06_IMAGE_ERROR_MESSAGES } from '@/api/schemas'
import {
  ConsoleServiceError,
  type ImageErrorMessageKey,
  type ImageErrorMessagesMap,
  type ImageUpscaleEngine,
  type SettingsLogLevel,
  type SystemSettingsPatch,
  type SystemSettingsSnapshot,
} from '@/contracts/console'
import type { SearchableSelectOption } from '@/components/ui/searchable-select'

/**
 * C06 系统设置纯函数逻辑库：
 * - 字段默认值、三态与枚举常量、校验器；
 * - 严格域隔离的最小增量补丁构造器 `buildSettingsDeltaPatch`（A22 核心不变量）；
 * - 409 generation_conflict 脱敏差异比对与基于最新基线的安全合并重提；
 * - 独立错误分类器与非秘密幂等键生成器。
 */

export type SettingsTopTabId =
  | 'basic'
  | 'channels'
  | 'api-docs'
  | 'image-errors'
  | 'security'

export type SettingsChannelTabId = 'chatgpt' | 'vivify' | 'igly'

export type SettingsSubRoutePath =
  | '/settings/basic'
  | '/settings/channels/chatgpt'
  | '/settings/channels/vivify'
  | '/settings/channels/igly'
  | '/settings/api-docs'
  | '/settings/image-errors'
  | '/settings/security'

export type SettingsConfigDomainSubPath =
  | '/settings/basic'
  | '/settings/channels/chatgpt'
  | '/settings/channels/vivify'
  | '/settings/channels/igly'
  | '/settings/image-errors'

export const SETTINGS_CONFIG_DOMAIN_PATHS: ReadonlySet<string> = new Set<string>([
  '/settings/basic',
  '/settings/channels/chatgpt',
  '/settings/channels/vivify',
  '/settings/channels/igly',
  '/settings/image-errors',
])

export function isSettingsConfigDomainPath(pathname: string): boolean {
  const normalized = pathname.replace(/\/+$/, '') || '/'
  return SETTINGS_CONFIG_DOMAIN_PATHS.has(normalized)
}

export function resolveSettingsTopTab(pathname: string): SettingsTopTabId {
  const normalized = pathname.replace(/\/+$/, '') || '/'
  if (normalized.startsWith('/settings/channels/')) return 'channels'
  if (normalized === '/settings/api-docs') return 'api-docs'
  if (normalized === '/settings/image-errors') return 'image-errors'
  if (normalized === '/settings/security') return 'security'
  return 'basic'
}

export function resolveSettingsPageTitle(pathname: string): string {
  const normalized = pathname.replace(/\/+$/, '') || '/'
  switch (normalized) {
    case '/settings/channels/chatgpt':
      return 'ChatGPT 渠道'
    case '/settings/channels/vivify':
      return 'Vivify 渠道'
    case '/settings/channels/igly':
      return 'igly 渠道'
    case '/settings/api-docs':
      return '接口接入'
    case '/settings/image-errors':
      return '图片错误提示'
    case '/settings/security':
      return '访问控制'
    default:
      return '基础配置'
  }
}

export function resolveSettingsSubRoutePath(
  pathname: string,
): SettingsSubRoutePath {
  const normalized = pathname.replace(/\/+$/, '') || '/'
  switch (normalized) {
    case '/settings/channels/chatgpt':
    case '/settings/channels/vivify':
    case '/settings/channels/igly':
    case '/settings/api-docs':
    case '/settings/image-errors':
    case '/settings/security':
      return normalized
    default:
      return '/settings/basic'
  }
}

export const FORBIDDEN_CHATGPT_MODEL_PREFIXES = [
  'vivify-',
  'igly-',
  'firefly-',
  'gptimage2-',
  'elss-',
  'tokshub-',
] as const

export const VIVIFY_DEFAULT_MODEL_SUGGESTIONS = [
  'vivify-gpt-image-2',
  'vivify-gpt-image-2.5-flare',
  'vivify-gpt-image-2.5-sunburst',
  'vivify-gpt-image-1.5',
  'vivify-nano-banana-pro',
  'vivify-nano-banana-2',
  'vivify-wan-2.7-image',
  'vivify-flux-2',
] as const

export const IGLY_DEFAULT_MODEL_SUGGESTIONS = [
  'igly-nano-banana-2',
  'igly-nano-banana-2-lite',
  'igly-flash',
  'igly-pro',
  'igly-gpt-image-2.5',
  'igly-gpt-image-2',
  'igly-seedream-5-lite',
  'igly-seedream-5-pro',
] as const

export const SETTINGS_LOG_LEVEL_OPTIONS: readonly {
  readonly value: SettingsLogLevel
  readonly label: string
  readonly desc: string
}[] = [
  { value: 'debug', label: 'debug', desc: '详细调试过程日志' },
  { value: 'info', label: 'info', desc: '常规运行与请求信息' },
  { value: 'warning', label: 'warning', desc: '可恢复异常与降级告警' },
  { value: 'error', label: 'error', desc: '执行失败与错误记录' },
] as const

export const IMAGE_UPSCALE_ENGINE_OPTIONS: readonly SearchableSelectOption[] = [
  {
    value: 'sharp_lanczos3',
    label: 'sharp_lanczos3',
    hint: '默认 Lanczos3 重采样引擎',
  },
  {
    value: 'pillow_lanczos',
    label: 'pillow_lanczos',
    hint: 'Lanczos 兼容重采样引擎',
  },
]

export type TriStateMode = 'follow' | 'on' | 'off'

export const TRI_STATE_POLICY_OPTIONS: readonly SearchableSelectOption[] = [
  { value: 'follow', label: '跟随全局', hint: '继承基础配置中的全局默认策略' },
  { value: 'on', label: '开启', hint: '仅对本渠道强制开启' },
  { value: 'off', label: '关闭', hint: '仅对本渠道强制关闭' },
]

export function triStateToMode(value: boolean | null | undefined): TriStateMode {
  if (value === true) return 'on'
  if (value === false) return 'off'
  return 'follow'
}

export function modeToTriState(mode: string): boolean | null {
  if (mode === 'on') return true
  if (mode === 'off') return false
  return null
}

export function formatTriStateLabel(
  value: boolean | null | undefined,
  globalFallback?: boolean,
): string {
  if (value === true) return '开启'
  if (value === false) return '关闭'
  if (typeof globalFallback === 'boolean') {
    return `跟随全局（当前${globalFallback ? '开' : '关'}）`
  }
  return '跟随全局'
}

export const IMAGE_ERROR_MESSAGE_FIELDS: readonly {
  readonly key: ImageErrorMessageKey
  readonly label: string
  readonly placeholder: string
  readonly help?: string
}[] = [
  {
    key: 'fallback',
    label: '兜底错误',
    placeholder: DEFAULT_C06_IMAGE_ERROR_MESSAGES.fallback,
  },
  {
    key: 'quota',
    label: '额度耗尽',
    placeholder: DEFAULT_C06_IMAGE_ERROR_MESSAGES.quota,
  },
  {
    key: 'no_account',
    label: '账号暂不可用',
    placeholder: DEFAULT_C06_IMAGE_ERROR_MESSAGES.no_account,
  },
  {
    key: 'local_busy',
    label: '本地繁忙 / 无可用账号',
    placeholder: DEFAULT_C06_IMAGE_ERROR_MESSAGES.local_busy,
  },
  {
    key: 'unsupported_model',
    label: '模型不支持',
    placeholder: DEFAULT_C06_IMAGE_ERROR_MESSAGES.unsupported_model,
  },
  {
    key: 'poll_timeout',
    label: '轮询超时',
    placeholder: DEFAULT_C06_IMAGE_ERROR_MESSAGES.poll_timeout,
  },
  {
    key: 'stream_interrupted',
    label: '上游断流',
    placeholder: DEFAULT_C06_IMAGE_ERROR_MESSAGES.stream_interrupted,
  },
  {
    key: 'connection_failed',
    label: '连接失败',
    placeholder: DEFAULT_C06_IMAGE_ERROR_MESSAGES.connection_failed,
  },
  {
    key: 'connection_timeout',
    label: '连接超时',
    placeholder: DEFAULT_C06_IMAGE_ERROR_MESSAGES.connection_timeout,
  },
  {
    key: 'token_invalid',
    label: '账号状态异常',
    placeholder: DEFAULT_C06_IMAGE_ERROR_MESSAGES.token_invalid,
  },
  {
    key: 'text_reply',
    label: '返回文本但无图',
    placeholder: DEFAULT_C06_IMAGE_ERROR_MESSAGES.text_reply,
    help: '可使用 {text} 指定上游文本插入位置；未写占位符时会自动追加到下一行。',
  },
] as const

export interface ManagedChannelDraft {
  enabled: boolean
  genTimeoutSecInput: string
  pollIntervalSecInput: string
  retryMaxAttemptsInput: string
  defaultModel: string
  baseUrl: string
  creditsTtlMinutesInput: string
  autoRemoveInvalid: boolean | null
  autoRemoveExhausted: boolean | null
  probeIntervalMinutesInput: string
}

export interface SettingsDraft {
  // 基础配置
  baseUrl: string
  logRetentionDaysInput: string
  imageAccountConcurrencyInput: string
  imageUpscaleEnabled: boolean
  imageUpscaleEngine: ImageUpscaleEngine
  autoRemoveInvalidAccounts: boolean
  autoRemoveRateLimitedAccounts: boolean
  logLevels: SettingsLogLevel[]
  globalSystemPrompt: string
  sensitiveWordsText: string
  // ChatGPT
  imageModelName: string
  defaultUpstreamModelName: string
  imageCodexModel: string
  imageCodexImageModel: string
  imageCodexTimeoutSecsInput: string
  imageAccountDailyLimitInput: string
  chatgptAutoRemoveInvalid: boolean | null
  chatgptAutoRemoveExhausted: boolean | null
  chatgptProbeIntervalInput: string
  imagePollInitialWaitSecsInput: string
  imagePollIntervalSecsInput: string
  imagePollTimeoutSecsInput: string
  imageStreamTimeoutSecsInput: string
  imageTimeoutRetrySecsInput: string
  imageSettleEnabled: boolean
  imageSettleSecsInput: string
  imageRemoveConversationAfterResult: boolean
  // Vivify / igly
  vivify: ManagedChannelDraft
  igly: ManagedChannelDraft
  // 图片错误提示
  imageErrorFriendlyEnabled: boolean
  imageErrorMessages: ImageErrorMessagesMap
}

export function createSettingsDraftFromSnapshot(
  snapshot: SystemSettingsSnapshot,
): SettingsDraft {
  return {
    baseUrl: snapshot.baseUrl,
    logRetentionDaysInput: String(snapshot.logRetentionDays),
    imageAccountConcurrencyInput: String(snapshot.imageAccountConcurrency),
    imageUpscaleEnabled: snapshot.imageUpscaleEnabled,
    imageUpscaleEngine: snapshot.imageUpscaleEngine,
    autoRemoveInvalidAccounts: snapshot.autoRemoveInvalidAccounts,
    autoRemoveRateLimitedAccounts: snapshot.autoRemoveRateLimitedAccounts,
    logLevels: [...snapshot.logLevels],
    globalSystemPrompt: snapshot.globalSystemPrompt,
    sensitiveWordsText: snapshot.sensitiveWords.join('\n'),
    imageModelName: snapshot.imageModelName,
    defaultUpstreamModelName: snapshot.defaultUpstreamModelName,
    imageCodexModel: snapshot.imageCodexModel,
    imageCodexImageModel: snapshot.imageCodexImageModel,
    imageCodexTimeoutSecsInput: String(snapshot.imageCodexTimeoutSecs),
    imageAccountDailyLimitInput: String(snapshot.imageAccountDailyLimit),
    chatgptAutoRemoveInvalid: snapshot.channels.chatgpt.autoRemoveInvalid,
    chatgptAutoRemoveExhausted: snapshot.channels.chatgpt.autoRemoveExhausted,
    chatgptProbeIntervalInput: String(
      snapshot.channels.chatgpt.probeIntervalMinutes,
    ),
    imagePollInitialWaitSecsInput: String(snapshot.imagePollInitialWaitSecs),
    imagePollIntervalSecsInput: String(snapshot.imagePollIntervalSecs),
    imagePollTimeoutSecsInput: String(snapshot.imagePollTimeoutSecs),
    imageStreamTimeoutSecsInput: String(snapshot.imageStreamTimeoutSecs),
    imageTimeoutRetrySecsInput: String(snapshot.imageTimeoutRetrySecs),
    imageSettleEnabled: snapshot.imageSettleEnabled,
    imageSettleSecsInput: String(snapshot.imageSettleSecs),
    imageRemoveConversationAfterResult:
      snapshot.imageRemoveConversationAfterResult,
    vivify: {
      enabled: snapshot.channels.vivify.enabled,
      genTimeoutSecInput: String(snapshot.channels.vivify.genTimeoutSec),
      pollIntervalSecInput: String(snapshot.channels.vivify.pollIntervalSec),
      retryMaxAttemptsInput: String(snapshot.channels.vivify.retryMaxAttempts),
      defaultModel: snapshot.channels.vivify.defaultModel,
      baseUrl: snapshot.channels.vivify.baseUrl,
      creditsTtlMinutesInput: String(snapshot.channels.vivify.creditsTtlMinutes),
      autoRemoveInvalid: snapshot.channels.vivify.autoRemoveInvalid,
      autoRemoveExhausted: snapshot.channels.vivify.autoRemoveExhausted,
      probeIntervalMinutesInput: String(
        snapshot.channels.vivify.probeIntervalMinutes,
      ),
    },
    igly: {
      enabled: snapshot.channels.igly.enabled,
      genTimeoutSecInput: String(snapshot.channels.igly.genTimeoutSec),
      pollIntervalSecInput: String(snapshot.channels.igly.pollIntervalSec),
      retryMaxAttemptsInput: String(snapshot.channels.igly.retryMaxAttempts),
      defaultModel: snapshot.channels.igly.defaultModel,
      baseUrl: snapshot.channels.igly.baseUrl,
      creditsTtlMinutesInput: String(snapshot.channels.igly.creditsTtlMinutes),
      autoRemoveInvalid: snapshot.channels.igly.autoRemoveInvalid,
      autoRemoveExhausted: snapshot.channels.igly.autoRemoveExhausted,
      probeIntervalMinutesInput: String(
        snapshot.channels.igly.probeIntervalMinutes,
      ),
    },
    imageErrorFriendlyEnabled: snapshot.imageErrorFriendlyEnabled,
    imageErrorMessages: { ...snapshot.imageErrorMessages },
  }
}

// ---------------------------------------------------------------------------
// 校验与规范化辅助函数
// ---------------------------------------------------------------------------

function hasWhitespaceOrControl(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i)
    if (code <= 0x20 || code === 0x7f) return true
  }
  return /\s/.test(value)
}

function hasControlChar(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i)
    if (code < 0x20 || code === 0x7f) return true
  }
  return false
}

export function validateHttpBaseUrlInput(
  raw: string,
  label: string,
  options: { allowEmpty: boolean },
): string {
  const text = String(raw ?? '')
  if (hasControlChar(text)) {
    return `${label}不能包含非法控制字符。`
  }
  const trimmed = text.trim()
  if (!trimmed) {
    return options.allowEmpty ? '' : `${label}不能为空，请填写有效的 http:// 或 https:// 地址。`
  }
  if (/\s/.test(trimmed)) {
    return `${label}不能包含空白字符。`
  }
  if (trimmed.includes('?') || trimmed.includes('#')) {
    return `${label}不能包含查询参数（?）或片段（#）。`
  }
  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    return `${label}必须为合法的 http:// 或 https:// 地址。`
  }
  const protocol = parsed.protocol.toLowerCase()
  if ((protocol !== 'http:' && protocol !== 'https:') || !parsed.hostname) {
    return `${label}仅支持包含有效主机名的 http:// 或 https:// 地址。`
  }
  if (parsed.username || parsed.password) {
    return `${label}不允许内嵌用户名或密码。`
  }
  return ''
}

export function validateChatGptModelNameInput(raw: string): string {
  const text = String(raw ?? '')
  if (hasControlChar(text)) {
    return '对外生图模型名称不能包含非法控制字符。'
  }
  const trimmed = text.trim()
  if (!trimmed) return ''
  if (hasWhitespaceOrControl(trimmed)) {
    return '对外生图模型名称不能包含空白或控制字符。'
  }
  const lower = trimmed.toLowerCase()
  for (const prefix of FORBIDDEN_CHATGPT_MODEL_PREFIXES) {
    if (lower.startsWith(prefix)) {
      return `对外生图模型名称不能使用他渠道或已删除渠道前缀「${prefix}」。`
    }
  }
  return ''
}

function validateModelTokenInput(raw: string, label: string): string {
  const text = String(raw ?? '')
  if (hasControlChar(text)) {
    return `${label}不能包含非法控制字符。`
  }
  const trimmed = text.trim()
  if (!trimmed) return ''
  if (hasWhitespaceOrControl(trimmed)) {
    return `${label}不能包含空白或控制字符。`
  }
  return ''
}

function parseStrictIntField(
  raw: string,
  label: string,
  min: number,
  max?: number,
): { ok: true; value: number } | { ok: false; error: string } {
  const trimmed = String(raw ?? '').trim()
  if (!trimmed || !/^-?\d+$/.test(trimmed)) {
    return {
      ok: false,
      error:
        typeof max === 'number'
          ? `${label}必须为 ${min}–${max} 之间的整数。`
          : `${label}必须为大于等于 ${min} 的整数。`,
    }
  }
  const num = Number(trimmed)
  if (!Number.isSafeInteger(num) || num < min || (typeof max === 'number' && num > max)) {
    return {
      ok: false,
      error:
        typeof max === 'number'
          ? `${label}必须在 ${min}–${max} 之间。`
          : `${label}必须大于等于 ${min}。`,
    }
  }
  return { ok: true, value: num }
}

function parseStrictNumberField(
  raw: string,
  label: string,
  min: number,
): { ok: true; value: number } | { ok: false; error: string } {
  const trimmed = String(raw ?? '').trim()
  if (!trimmed) {
    return { ok: false, error: `${label}必须为大于等于 ${min} 的数值。` }
  }
  const num = Number(trimmed)
  if (!Number.isFinite(num) || num < min) {
    return { ok: false, error: `${label}必须为大于等于 ${min} 的数值。` }
  }
  return { ok: true, value: num }
}

export function parseSensitiveWordsText(raw: string): string[] {
  return String(raw ?? '')
    .split(/\r?\n/)
    .map((item) => item.trim())
    .filter(Boolean)
}

function normalizeLogLevelsCanonical(levels: readonly SettingsLogLevel[]): SettingsLogLevel[] {
  const order: SettingsLogLevel[] = ['debug', 'info', 'warning', 'error']
  const set = new Set(levels)
  return order.filter((lvl) => set.has(lvl))
}

function areStringArraysEqual(
  a: readonly string[],
  b: readonly string[],
): boolean {
  if (a.length !== b.length) return false
  for (let i = 0; i < a.length; i += 1) {
    if (a[i] !== b[i]) return false
  }
  return true
}

export interface SettingsValidationIssue {
  readonly fieldKey: string
  readonly section: SettingsConfigDomainSubPath
  readonly fieldId: string
  readonly label: string
  readonly message: string
}

export interface SettingsValidationResult {
  readonly valid: boolean
  readonly fieldErrors: Readonly<Record<string, string>>
  readonly issues: readonly SettingsValidationIssue[]
}

export function validateSettingsDraft(
  draft: SettingsDraft,
): SettingsValidationResult {
  const fieldErrors: Record<string, string> = {}
  const issues: SettingsValidationIssue[] = []

  const addError = (
    fieldKey: string,
    section: SettingsConfigDomainSubPath,
    fieldId: string,
    label: string,
    message: string,
  ) => {
    if (!message) return
    fieldErrors[fieldKey] = message
    issues.push({ fieldKey, section, fieldId, label, message })
  }

  // 1. 基础配置
  const baseUrlErr = validateHttpBaseUrlInput(draft.baseUrl, '图片访问地址', {
    allowEmpty: true,
  })
  addError('baseUrl', '/settings/basic', 'settings-base-url', '图片访问地址', baseUrlErr)

  const logRet = parseStrictIntField(draft.logRetentionDaysInput, '日志自动清理天数', 1)
  if (!logRet.ok) {
    addError(
      'logRetentionDays',
      '/settings/basic',
      'settings-log-retention-days',
      '日志自动清理天数',
      logRet.error,
    )
  }

  const concurrency = parseStrictIntField(
    draft.imageAccountConcurrencyInput,
    '单账号图片并发上限',
    1,
  )
  if (!concurrency.ok) {
    addError(
      'imageAccountConcurrency',
      '/settings/basic',
      'settings-image-account-concurrency',
      '单账号图片并发上限',
      concurrency.error,
    )
  }

  // 2. ChatGPT 渠道
  addError(
    'imageModelName',
    '/settings/channels/chatgpt',
    'settings-chatgpt-image-model-name',
    '对外生图模型名称',
    validateChatGptModelNameInput(draft.imageModelName),
  )
  addError(
    'defaultUpstreamModelName',
    '/settings/channels/chatgpt',
    'settings-chatgpt-upstream-model',
    '网页端上游模型',
    validateModelTokenInput(draft.defaultUpstreamModelName, '网页端上游模型'),
  )
  addError(
    'imageCodexModel',
    '/settings/channels/chatgpt',
    'settings-chatgpt-codex-model',
    'Codex 编排模型',
    validateModelTokenInput(draft.imageCodexModel, 'Codex 编排模型'),
  )
  addError(
    'imageCodexImageModel',
    '/settings/channels/chatgpt',
    'settings-chatgpt-codex-image-model',
    'Codex 画图模型',
    validateModelTokenInput(draft.imageCodexImageModel, 'Codex 画图模型'),
  )

  const codexTimeout = parseStrictIntField(
    draft.imageCodexTimeoutSecsInput,
    'Codex 生图超时（秒）',
    30,
    3600,
  )
  if (!codexTimeout.ok) {
    addError(
      'imageCodexTimeoutSecs',
      '/settings/channels/chatgpt',
      'settings-chatgpt-codex-timeout',
      'Codex 生图超时',
      codexTimeout.error,
    )
  }

  const dailyLimit = parseStrictIntField(
    draft.imageAccountDailyLimitInput,
    '单号每日生图软上限',
    0,
  )
  if (!dailyLimit.ok) {
    addError(
      'imageAccountDailyLimit',
      '/settings/channels/chatgpt',
      'settings-chatgpt-daily-limit',
      '单号每日生图软上限',
      dailyLimit.error,
    )
  }

  const chatgptProbe = parseStrictIntField(
    draft.chatgptProbeIntervalInput,
    'ChatGPT 探活间隔（分钟）',
    1,
  )
  if (!chatgptProbe.ok) {
    addError(
      'chatgptProbeInterval',
      '/settings/channels/chatgpt',
      'settings-chatgpt-probe-interval',
      'ChatGPT 探活间隔',
      chatgptProbe.error,
    )
  }

  const pollInit = parseStrictIntField(
    draft.imagePollInitialWaitSecsInput,
    '轮询首轮等待（秒）',
    0,
  )
  if (!pollInit.ok) {
    addError(
      'imagePollInitialWaitSecs',
      '/settings/channels/chatgpt',
      'settings-chatgpt-poll-initial-wait',
      '轮询首轮等待',
      pollInit.error,
    )
  }

  const pollInterval = parseStrictIntField(
    draft.imagePollIntervalSecsInput,
    '轮询间隔（秒）',
    1,
  )
  if (!pollInterval.ok) {
    addError(
      'imagePollIntervalSecs',
      '/settings/channels/chatgpt',
      'settings-chatgpt-poll-interval',
      '轮询间隔',
      pollInterval.error,
    )
  }

  const pollTimeout = parseStrictIntField(
    draft.imagePollTimeoutSecsInput,
    '图片轮询超时（秒）',
    1,
  )
  if (!pollTimeout.ok) {
    addError(
      'imagePollTimeoutSecs',
      '/settings/channels/chatgpt',
      'settings-chatgpt-poll-timeout',
      '图片轮询超时',
      pollTimeout.error,
    )
  }

  const streamTimeout = parseStrictIntField(
    draft.imageStreamTimeoutSecsInput,
    '上游流超时（秒）',
    1,
  )
  if (!streamTimeout.ok) {
    addError(
      'imageStreamTimeoutSecs',
      '/settings/channels/chatgpt',
      'settings-chatgpt-stream-timeout',
      '上游流超时',
      streamTimeout.error,
    )
  }

  const timeoutRetry = parseStrictIntField(
    draft.imageTimeoutRetrySecsInput,
    '超时继续等待（秒）',
    1,
  )
  if (!timeoutRetry.ok) {
    addError(
      'imageTimeoutRetrySecs',
      '/settings/channels/chatgpt',
      'settings-chatgpt-timeout-retry',
      '超时继续等待',
      timeoutRetry.error,
    )
  }

  if (draft.imageSettleEnabled) {
    const settleSecs = parseStrictNumberField(
      draft.imageSettleSecsInput,
      '二次确认等待（秒）',
      0.5,
    )
    if (!settleSecs.ok) {
      addError(
        'imageSettleSecs',
        '/settings/channels/chatgpt',
        'settings-chatgpt-settle-secs',
        '二次确认等待',
        settleSecs.error,
      )
    }
  }

  // 3. Vivify / igly 渠道
  const validateManagedChannel = (
    channelId: 'vivify' | 'igly',
    displayName: string,
    section: SettingsConfigDomainSubPath,
    ch: ManagedChannelDraft,
  ) => {
    const genTimeout = parseStrictIntField(
      ch.genTimeoutSecInput,
      `${displayName} 生成超时（秒）`,
      1,
    )
    if (!genTimeout.ok) {
      addError(
        `${channelId}.genTimeoutSec`,
        section,
        `settings-${channelId}-gen-timeout`,
        `${displayName} 生成超时`,
        genTimeout.error,
      )
    }

    const chPoll = parseStrictIntField(
      ch.pollIntervalSecInput,
      `${displayName} 轮询间隔（秒）`,
      1,
    )
    if (!chPoll.ok) {
      addError(
        `${channelId}.pollIntervalSec`,
        section,
        `settings-${channelId}-poll-interval`,
        `${displayName} 轮询间隔`,
        chPoll.error,
      )
    }

    const chRetry = parseStrictIntField(
      ch.retryMaxAttemptsInput,
      `${displayName} 最大重试次数`,
      1,
    )
    if (!chRetry.ok) {
      addError(
        `${channelId}.retryMaxAttempts`,
        section,
        `settings-${channelId}-retry-max`,
        `${displayName} 最大重试次数`,
        chRetry.error,
      )
    }

    const modelErr = validateModelTokenInput(
      ch.defaultModel,
      `${displayName} 默认模型`,
    )
    addError(
      `${channelId}.defaultModel`,
      section,
      `settings-${channelId}-default-model`,
      `${displayName} 默认模型`,
      modelErr,
    )

    const chUrlErr = validateHttpBaseUrlInput(
      ch.baseUrl,
      `${displayName} 站点 Base URL`,
      { allowEmpty: false },
    )
    addError(
      `${channelId}.baseUrl`,
      section,
      `settings-${channelId}-base-url`,
      `${displayName} Base URL`,
      chUrlErr,
    )

    const creditsTtl = parseStrictIntField(
      ch.creditsTtlMinutesInput,
      `${displayName} 余额有效期（分钟）`,
      1,
    )
    if (!creditsTtl.ok) {
      addError(
        `${channelId}.creditsTtlMinutes`,
        section,
        `settings-${channelId}-credits-ttl`,
        `${displayName} 余额有效期`,
        creditsTtl.error,
      )
    }

    const chProbe = parseStrictIntField(
      ch.probeIntervalMinutesInput,
      `${displayName} 探活间隔（分钟）`,
      1,
    )
    if (!chProbe.ok) {
      addError(
        `${channelId}.probeIntervalMinutes`,
        section,
        `settings-${channelId}-probe-interval`,
        `${displayName} 探活间隔`,
        chProbe.error,
      )
    }
  }

  validateManagedChannel('vivify', 'Vivify', '/settings/channels/vivify', draft.vivify)
  validateManagedChannel('igly', 'igly', '/settings/channels/igly', draft.igly)

  return {
    valid: issues.length === 0,
    fieldErrors,
    issues,
  }
}

// ---------------------------------------------------------------------------
// 最小增量补丁构造器与脏项计数（A22 核心域隔离守卫）
// ---------------------------------------------------------------------------

export interface ChangedSettingsField {
  readonly key: string
  readonly label: string
  readonly restartRequired: boolean
  readonly oldDisplay: string
  readonly newDisplay: string
}

export interface BuildSettingsDeltaResult {
  readonly patch: SystemSettingsPatch
  readonly changedFields: readonly ChangedSettingsField[]
  readonly dirtyCount: number
  readonly restartRequiredLabels: readonly string[]
}

function summarizeTextValue(text: string, maxLen = 36): string {
  const trimmed = text.trim()
  if (!trimmed) return '（空）'
  return trimmed.length > maxLen ? `${trimmed.slice(0, maxLen - 1)}…` : trimmed
}

function parseIntOrFallback(raw: string, fallback: number): number {
  const trimmed = raw.trim()
  if (!/^-?\d+$/.test(trimmed)) return fallback
  const n = Number(trimmed)
  return Number.isSafeInteger(n) ? n : fallback
}

function parseNumOrFallback(raw: string, fallback: number): number {
  const trimmed = raw.trim()
  if (!trimmed) return fallback
  const n = Number(trimmed)
  return Number.isFinite(n) ? n : fallback
}

/**
 * 仅提取本域（C06）有真实变化的字段构造最小增量补丁：
 * - 绝不携带未改动字段；
 * - 绝不携带 proxy / fallback_proxy / proxy_runtime / image_storage / image_retention_days /
 *   backup / ai_review / ip_access / trusted_proxies 或已删除四渠道（firefly/gptimage2/elss/tokshub）；
 * - Vivify 与 igly 仅写入 `channels.vivify.*` / `channels.igly.*`（严禁平铺旧键）。
 */
export function buildSettingsDeltaPatch(
  draft: SettingsDraft,
  baseline: SystemSettingsSnapshot,
): BuildSettingsDeltaResult {
  const patch: SystemSettingsPatch = {}
  const changedFields: ChangedSettingsField[] = []
  let invalidInputDirtyExtra = 0

  const recordChange = (
    key: string,
    label: string,
    oldDisplay: string,
    newDisplay: string,
    restartRequired = false,
  ) => {
    changedFields.push({ key, label, restartRequired, oldDisplay, newDisplay })
  }

  // --- 基础配置 ---
  const nextBaseUrl = draft.baseUrl.trim().replace(/\/+$/, '')
  if (nextBaseUrl !== baseline.baseUrl) {
    patch.base_url = nextBaseUrl
    recordChange(
      'base_url',
      '图片访问地址',
      baseline.baseUrl || '（未设置）',
      nextBaseUrl || '（未设置）',
    )
  }

  const logRetValid = parseStrictIntField(draft.logRetentionDaysInput, '', 1)
  if (logRetValid.ok) {
    if (logRetValid.value !== baseline.logRetentionDays) {
      patch.log_retention_days = logRetValid.value
      recordChange(
        'log_retention_days',
        '日志自动清理天数',
        `${baseline.logRetentionDays} 天`,
        `${logRetValid.value} 天`,
        true,
      )
    }
  } else if (draft.logRetentionDaysInput.trim() !== String(baseline.logRetentionDays)) {
    invalidInputDirtyExtra += 1
  }

  const concValid = parseStrictIntField(draft.imageAccountConcurrencyInput, '', 1)
  if (concValid.ok) {
    if (concValid.value !== baseline.imageAccountConcurrency) {
      patch.image_account_concurrency = concValid.value
      recordChange(
        'image_account_concurrency',
        '单账号图片并发上限',
        String(baseline.imageAccountConcurrency),
        String(concValid.value),
      )
    }
  } else if (
    draft.imageAccountConcurrencyInput.trim() !==
    String(baseline.imageAccountConcurrency)
  ) {
    invalidInputDirtyExtra += 1
  }

  if (draft.imageUpscaleEnabled !== baseline.imageUpscaleEnabled) {
    patch.image_upscale_enabled = draft.imageUpscaleEnabled
    recordChange(
      'image_upscale_enabled',
      '启用图片放大',
      baseline.imageUpscaleEnabled ? '开启' : '关闭',
      draft.imageUpscaleEnabled ? '开启' : '关闭',
    )
  }

  if (draft.imageUpscaleEngine !== baseline.imageUpscaleEngine) {
    patch.image_upscale_engine = draft.imageUpscaleEngine
    recordChange(
      'image_upscale_engine',
      '图片放大引擎',
      baseline.imageUpscaleEngine,
      draft.imageUpscaleEngine,
    )
  }

  if (draft.autoRemoveInvalidAccounts !== baseline.autoRemoveInvalidAccounts) {
    patch.auto_remove_invalid_accounts = draft.autoRemoveInvalidAccounts
    recordChange(
      'auto_remove_invalid_accounts',
      '全局自动移除异常账号',
      baseline.autoRemoveInvalidAccounts ? '开启' : '关闭',
      draft.autoRemoveInvalidAccounts ? '开启' : '关闭',
      true,
    )
  }

  if (
    draft.autoRemoveRateLimitedAccounts !==
    baseline.autoRemoveRateLimitedAccounts
  ) {
    patch.auto_remove_rate_limited_accounts = draft.autoRemoveRateLimitedAccounts
    recordChange(
      'auto_remove_rate_limited_accounts',
      '全局自动移除额度耗尽账号',
      baseline.autoRemoveRateLimitedAccounts ? '开启' : '关闭',
      draft.autoRemoveRateLimitedAccounts ? '开启' : '关闭',
      true,
    )
  }

  const nextLogLevels = normalizeLogLevelsCanonical(draft.logLevels)
  const baseLogLevels = normalizeLogLevelsCanonical(baseline.logLevels)
  if (!areStringArraysEqual(nextLogLevels, baseLogLevels)) {
    patch.log_levels = nextLogLevels
    recordChange(
      'log_levels',
      '控制台日志级别',
      baseLogLevels.length > 0 ? baseLogLevels.join(', ') : '默认（info / warning / error）',
      nextLogLevels.length > 0 ? nextLogLevels.join(', ') : '默认（info / warning / error）',
    )
  }

  const nextPrompt = draft.globalSystemPrompt.trim()
  if (nextPrompt !== baseline.globalSystemPrompt) {
    patch.global_system_prompt = nextPrompt
    recordChange(
      'global_system_prompt',
      '全局附加提示词',
      summarizeTextValue(baseline.globalSystemPrompt),
      summarizeTextValue(nextPrompt),
    )
  }

  const nextWords = parseSensitiveWordsText(draft.sensitiveWordsText)
  if (!areStringArraysEqual(nextWords, baseline.sensitiveWords)) {
    patch.sensitive_words = nextWords
    recordChange(
      'sensitive_words',
      '敏感词列表',
      `${baseline.sensitiveWords.length} 条`,
      `${nextWords.length} 条`,
    )
  }

  // --- ChatGPT ---
  const nextImageModel = draft.imageModelName.trim() || 'gpt-image-2.6'
  if (nextImageModel !== baseline.imageModelName) {
    patch.image_model_name = nextImageModel
    recordChange(
      'image_model_name',
      'ChatGPT 对外生图模型名',
      baseline.imageModelName,
      nextImageModel,
    )
  } else if (validateChatGptModelNameInput(draft.imageModelName) !== '') {
    invalidInputDirtyExtra += 1
  }

  const nextUpstreamModel = draft.defaultUpstreamModelName.trim() || 'auto'
  if (nextUpstreamModel !== baseline.defaultUpstreamModelName) {
    patch.default_upstream_model_name = nextUpstreamModel
    recordChange(
      'default_upstream_model_name',
      'ChatGPT 网页端上游模型',
      baseline.defaultUpstreamModelName,
      nextUpstreamModel,
    )
  }

  const nextCodexModel = draft.imageCodexModel.trim() || 'gpt-6-luna'
  if (nextCodexModel !== baseline.imageCodexModel) {
    patch.image_codex_model = nextCodexModel
    recordChange(
      'image_codex_model',
      'Codex 编排模型',
      baseline.imageCodexModel,
      nextCodexModel,
    )
  }

  const nextCodexImageModel =
    draft.imageCodexImageModel.trim() || 'gpt-image-2.6'
  if (nextCodexImageModel !== baseline.imageCodexImageModel) {
    patch.image_codex_image_model = nextCodexImageModel
    recordChange(
      'image_codex_image_model',
      'Codex 画图模型',
      baseline.imageCodexImageModel,
      nextCodexImageModel,
    )
  }

  const codexTimeoutValid = parseStrictIntField(
    draft.imageCodexTimeoutSecsInput,
    '',
    30,
    3600,
  )
  if (codexTimeoutValid.ok) {
    if (codexTimeoutValid.value !== baseline.imageCodexTimeoutSecs) {
      patch.image_codex_timeout_secs = codexTimeoutValid.value
      recordChange(
        'image_codex_timeout_secs',
        'Codex 生图超时',
        `${baseline.imageCodexTimeoutSecs} 秒`,
        `${codexTimeoutValid.value} 秒`,
      )
    }
  } else if (
    draft.imageCodexTimeoutSecsInput.trim() !==
    String(baseline.imageCodexTimeoutSecs)
  ) {
    invalidInputDirtyExtra += 1
  }

  const dailyLimitValid = parseStrictIntField(
    draft.imageAccountDailyLimitInput,
    '',
    0,
  )
  if (dailyLimitValid.ok) {
    if (dailyLimitValid.value !== baseline.imageAccountDailyLimit) {
      patch.image_account_daily_limit = dailyLimitValid.value
      recordChange(
        'image_account_daily_limit',
        'ChatGPT 单号每日生图软上限',
        baseline.imageAccountDailyLimit === 0
          ? '0（不限）'
          : String(baseline.imageAccountDailyLimit),
        dailyLimitValid.value === 0
          ? '0（不限）'
          : String(dailyLimitValid.value),
      )
    }
  } else if (
    draft.imageAccountDailyLimitInput.trim() !==
    String(baseline.imageAccountDailyLimit)
  ) {
    invalidInputDirtyExtra += 1
  }

  const channelsPatch: NonNullable<SystemSettingsPatch['channels']> = {}
  const chatgptChannelPatch: NonNullable<
    NonNullable<SystemSettingsPatch['channels']>['chatgpt']
  > = {}

  if (
    draft.chatgptAutoRemoveInvalid !==
    baseline.channels.chatgpt.autoRemoveInvalid
  ) {
    chatgptChannelPatch.auto_remove_invalid = draft.chatgptAutoRemoveInvalid
    recordChange(
      'channels.chatgpt.auto_remove_invalid',
      'ChatGPT 自动移除异常账号',
      formatTriStateLabel(baseline.channels.chatgpt.autoRemoveInvalid),
      formatTriStateLabel(draft.chatgptAutoRemoveInvalid),
    )
  }

  if (
    draft.chatgptAutoRemoveExhausted !==
    baseline.channels.chatgpt.autoRemoveExhausted
  ) {
    chatgptChannelPatch.auto_remove_exhausted = draft.chatgptAutoRemoveExhausted
    recordChange(
      'channels.chatgpt.auto_remove_exhausted',
      'ChatGPT 自动移除额度耗尽账号',
      formatTriStateLabel(baseline.channels.chatgpt.autoRemoveExhausted),
      formatTriStateLabel(draft.chatgptAutoRemoveExhausted),
    )
  }

  const chatgptProbeValid = parseStrictIntField(
    draft.chatgptProbeIntervalInput,
    '',
    1,
  )
  if (chatgptProbeValid.ok) {
    if (
      chatgptProbeValid.value !== baseline.channels.chatgpt.probeIntervalMinutes
    ) {
      // 同步写入顶层 refresh_account_interval_minute 与 channels.chatgpt.probe_interval_minutes
      patch.refresh_account_interval_minute = chatgptProbeValid.value
      chatgptChannelPatch.probe_interval_minutes = chatgptProbeValid.value
      recordChange(
        'refresh_account_interval_minute',
        'ChatGPT 探活间隔',
        `${baseline.channels.chatgpt.probeIntervalMinutes} 分钟`,
        `${chatgptProbeValid.value} 分钟`,
        true,
      )
    }
  } else if (
    draft.chatgptProbeIntervalInput.trim() !==
    String(baseline.channels.chatgpt.probeIntervalMinutes)
  ) {
    invalidInputDirtyExtra += 1
  }

  if (Object.keys(chatgptChannelPatch).length > 0) {
    channelsPatch.chatgpt = chatgptChannelPatch
  }

  const pollInitValid = parseStrictIntField(
    draft.imagePollInitialWaitSecsInput,
    '',
    0,
  )
  if (pollInitValid.ok) {
    if (pollInitValid.value !== baseline.imagePollInitialWaitSecs) {
      patch.image_poll_initial_wait_secs = pollInitValid.value
      recordChange(
        'image_poll_initial_wait_secs',
        '轮询首轮等待',
        `${baseline.imagePollInitialWaitSecs} 秒`,
        `${pollInitValid.value} 秒`,
      )
    }
  } else if (
    draft.imagePollInitialWaitSecsInput.trim() !==
    String(baseline.imagePollInitialWaitSecs)
  ) {
    invalidInputDirtyExtra += 1
  }

  const pollIntervalValid = parseStrictIntField(
    draft.imagePollIntervalSecsInput,
    '',
    1,
  )
  if (pollIntervalValid.ok) {
    if (pollIntervalValid.value !== baseline.imagePollIntervalSecs) {
      patch.image_poll_interval_secs = pollIntervalValid.value
      recordChange(
        'image_poll_interval_secs',
        '轮询间隔',
        `${baseline.imagePollIntervalSecs} 秒`,
        `${pollIntervalValid.value} 秒`,
      )
    }
  } else if (
    draft.imagePollIntervalSecsInput.trim() !==
    String(baseline.imagePollIntervalSecs)
  ) {
    invalidInputDirtyExtra += 1
  }

  const pollTimeoutValid = parseStrictIntField(
    draft.imagePollTimeoutSecsInput,
    '',
    1,
  )
  if (pollTimeoutValid.ok) {
    if (pollTimeoutValid.value !== baseline.imagePollTimeoutSecs) {
      patch.image_poll_timeout_secs = pollTimeoutValid.value
      recordChange(
        'image_poll_timeout_secs',
        '图片轮询超时',
        `${baseline.imagePollTimeoutSecs} 秒`,
        `${pollTimeoutValid.value} 秒`,
      )
    }
  } else if (
    draft.imagePollTimeoutSecsInput.trim() !==
    String(baseline.imagePollTimeoutSecs)
  ) {
    invalidInputDirtyExtra += 1
  }

  const streamTimeoutValid = parseStrictIntField(
    draft.imageStreamTimeoutSecsInput,
    '',
    1,
  )
  if (streamTimeoutValid.ok) {
    if (streamTimeoutValid.value !== baseline.imageStreamTimeoutSecs) {
      patch.image_stream_timeout_secs = streamTimeoutValid.value
      recordChange(
        'image_stream_timeout_secs',
        '上游流超时',
        `${baseline.imageStreamTimeoutSecs} 秒`,
        `${streamTimeoutValid.value} 秒`,
      )
    }
  } else if (
    draft.imageStreamTimeoutSecsInput.trim() !==
    String(baseline.imageStreamTimeoutSecs)
  ) {
    invalidInputDirtyExtra += 1
  }

  const retryTimeoutValid = parseStrictIntField(
    draft.imageTimeoutRetrySecsInput,
    '',
    1,
  )
  if (retryTimeoutValid.ok) {
    if (retryTimeoutValid.value !== baseline.imageTimeoutRetrySecs) {
      patch.image_timeout_retry_secs = retryTimeoutValid.value
      recordChange(
        'image_timeout_retry_secs',
        '超时继续等待',
        `${baseline.imageTimeoutRetrySecs} 秒`,
        `${retryTimeoutValid.value} 秒`,
      )
    }
  } else if (
    draft.imageTimeoutRetrySecsInput.trim() !==
    String(baseline.imageTimeoutRetrySecs)
  ) {
    invalidInputDirtyExtra += 1
  }

  if (draft.imageSettleEnabled !== baseline.imageSettleEnabled) {
    patch.image_settle_enabled = draft.imageSettleEnabled
    recordChange(
      'image_settle_enabled',
      '图片二次确认机制',
      baseline.imageSettleEnabled ? '开启' : '关闭',
      draft.imageSettleEnabled ? '开启' : '关闭',
    )
  }

  if (draft.imageSettleEnabled) {
    const settleValid = parseStrictNumberField(
      draft.imageSettleSecsInput,
      '',
      0.5,
    )
    if (settleValid.ok) {
      if (settleValid.value !== baseline.imageSettleSecs) {
        patch.image_settle_secs = settleValid.value
        recordChange(
          'image_settle_secs',
          '二次确认等待',
          `${baseline.imageSettleSecs} 秒`,
          `${settleValid.value} 秒`,
        )
      }
    } else if (
      draft.imageSettleSecsInput.trim() !== String(baseline.imageSettleSecs)
    ) {
      invalidInputDirtyExtra += 1
    }
  }

  if (
    draft.imageRemoveConversationAfterResult !==
    baseline.imageRemoveConversationAfterResult
  ) {
    patch.image_remove_conversation_after_result =
      draft.imageRemoveConversationAfterResult
    recordChange(
      'image_remove_conversation_after_result',
      '图片成功后删除官网会话',
      baseline.imageRemoveConversationAfterResult ? '开启' : '关闭',
      draft.imageRemoveConversationAfterResult ? '开启' : '关闭',
    )
  }

  // --- Vivify / igly（严格写入 channels.<id>.*，严禁写平铺旧键） ---
  const diffManagedChannel = (
    channelId: 'vivify' | 'igly',
    displayName: string,
    defaultModelFallback: string,
    defaultBaseUrlFallback: string,
    chDraft: ManagedChannelDraft,
    chBase: SystemSettingsSnapshot['channels']['vivify'],
  ) => {
    const chPatch: NonNullable<
      NonNullable<SystemSettingsPatch['channels']>['vivify']
    > = {}

    if (chDraft.enabled !== chBase.enabled) {
      chPatch.enabled = chDraft.enabled
      recordChange(
        `channels.${channelId}.enabled`,
        `${displayName} 启用状态`,
        chBase.enabled ? '启用' : '停用',
        chDraft.enabled ? '启用' : '停用',
      )
    }

    const genT = parseStrictIntField(chDraft.genTimeoutSecInput, '', 1)
    if (genT.ok) {
      if (genT.value !== chBase.genTimeoutSec) {
        chPatch.gen_timeout_sec = genT.value
        recordChange(
          `channels.${channelId}.gen_timeout_sec`,
          `${displayName} 生成超时`,
          `${chBase.genTimeoutSec} 秒`,
          `${genT.value} 秒`,
        )
      }
    } else if (chDraft.genTimeoutSecInput.trim() !== String(chBase.genTimeoutSec)) {
      invalidInputDirtyExtra += 1
    }

    const pollS = parseStrictIntField(chDraft.pollIntervalSecInput, '', 1)
    if (pollS.ok) {
      if (pollS.value !== chBase.pollIntervalSec) {
        chPatch.poll_interval_sec = pollS.value
        recordChange(
          `channels.${channelId}.poll_interval_sec`,
          `${displayName} 轮询间隔`,
          `${chBase.pollIntervalSec} 秒`,
          `${pollS.value} 秒`,
        )
      }
    } else if (
      chDraft.pollIntervalSecInput.trim() !== String(chBase.pollIntervalSec)
    ) {
      invalidInputDirtyExtra += 1
    }

    const retryM = parseStrictIntField(chDraft.retryMaxAttemptsInput, '', 1)
    if (retryM.ok) {
      if (retryM.value !== chBase.retryMaxAttempts) {
        chPatch.retry_max_attempts = retryM.value
        recordChange(
          `channels.${channelId}.retry_max_attempts`,
          `${displayName} 最大重试次数`,
          String(chBase.retryMaxAttempts),
          String(retryM.value),
        )
      }
    } else if (
      chDraft.retryMaxAttemptsInput.trim() !== String(chBase.retryMaxAttempts)
    ) {
      invalidInputDirtyExtra += 1
    }

    const nextModel = chDraft.defaultModel.trim() || defaultModelFallback
    if (nextModel !== chBase.defaultModel) {
      chPatch.default_model = nextModel
      recordChange(
        `channels.${channelId}.default_model`,
        `${displayName} 默认模型`,
        chBase.defaultModel,
        nextModel,
      )
    }

    const nextUrl =
      chDraft.baseUrl.trim().replace(/\/+$/, '') || defaultBaseUrlFallback
    if (chDraft.baseUrl.trim() === '') {
      if (chBase.baseUrl !== '') {
        invalidInputDirtyExtra += 1
      }
    } else if (nextUrl !== chBase.baseUrl) {
      chPatch.base_url = nextUrl
      recordChange(
        `channels.${channelId}.base_url`,
        `${displayName} Base URL`,
        chBase.baseUrl,
        nextUrl,
      )
    }

    const ttlM = parseStrictIntField(chDraft.creditsTtlMinutesInput, '', 1)
    if (ttlM.ok) {
      if (ttlM.value !== chBase.creditsTtlMinutes) {
        chPatch.credits_ttl_minutes = ttlM.value
        recordChange(
          `channels.${channelId}.credits_ttl_minutes`,
          `${displayName} 余额有效期`,
          `${chBase.creditsTtlMinutes} 分钟`,
          `${ttlM.value} 分钟`,
        )
      }
    } else if (
      chDraft.creditsTtlMinutesInput.trim() !== String(chBase.creditsTtlMinutes)
    ) {
      invalidInputDirtyExtra += 1
    }

    if (chDraft.autoRemoveInvalid !== chBase.autoRemoveInvalid) {
      chPatch.auto_remove_invalid = chDraft.autoRemoveInvalid
      recordChange(
        `channels.${channelId}.auto_remove_invalid`,
        `${displayName} 自动移除异常账号`,
        formatTriStateLabel(chBase.autoRemoveInvalid),
        formatTriStateLabel(chDraft.autoRemoveInvalid),
      )
    }

    if (chDraft.autoRemoveExhausted !== chBase.autoRemoveExhausted) {
      chPatch.auto_remove_exhausted = chDraft.autoRemoveExhausted
      recordChange(
        `channels.${channelId}.auto_remove_exhausted`,
        `${displayName} 自动移除额度耗尽账号`,
        formatTriStateLabel(chBase.autoRemoveExhausted),
        formatTriStateLabel(chDraft.autoRemoveExhausted),
      )
    }

    const probeM = parseStrictIntField(chDraft.probeIntervalMinutesInput, '', 1)
    if (probeM.ok) {
      if (probeM.value !== chBase.probeIntervalMinutes) {
        chPatch.probe_interval_minutes = probeM.value
        recordChange(
          `channels.${channelId}.probe_interval_minutes`,
          `${displayName} 探活间隔`,
          `${chBase.probeIntervalMinutes} 分钟`,
          `${probeM.value} 分钟`,
        )
      }
    } else if (
      chDraft.probeIntervalMinutesInput.trim() !==
      String(chBase.probeIntervalMinutes)
    ) {
      invalidInputDirtyExtra += 1
    }

    if (Object.keys(chPatch).length > 0) {
      channelsPatch[channelId] = chPatch
    }
  }

  diffManagedChannel(
    'vivify',
    'Vivify',
    'vivify-gpt-image-2',
    'https://vivify.video',
    draft.vivify,
    baseline.channels.vivify,
  )
  diffManagedChannel(
    'igly',
    'igly',
    'igly-nano-banana-2',
    'https://igly.ai',
    draft.igly,
    baseline.channels.igly,
  )

  if (Object.keys(channelsPatch).length > 0) {
    patch.channels = channelsPatch
  }

  // --- 图片友好错误提示 ---
  if (draft.imageErrorFriendlyEnabled !== baseline.imageErrorFriendlyEnabled) {
    patch.image_error_friendly_enabled = draft.imageErrorFriendlyEnabled
    recordChange(
      'image_error_friendly_enabled',
      '图片错误提示友好化',
      baseline.imageErrorFriendlyEnabled ? '开启' : '关闭',
      draft.imageErrorFriendlyEnabled ? '开启' : '关闭',
    )
  }

  const normalizedNextErrMsgs = {} as ImageErrorMessagesMap
  let anyErrMsgChanged = false
  for (const field of IMAGE_ERROR_MESSAGE_FIELDS) {
    const nextVal =
      draft.imageErrorMessages[field.key].trim() ||
      DEFAULT_C06_IMAGE_ERROR_MESSAGES[field.key]
    normalizedNextErrMsgs[field.key] = nextVal
    if (nextVal !== baseline.imageErrorMessages[field.key]) {
      anyErrMsgChanged = true
      recordChange(
        `image_error_messages.${field.key}`,
        `错误文案 · ${field.label}`,
        summarizeTextValue(baseline.imageErrorMessages[field.key]),
        summarizeTextValue(nextVal),
      )
    }
  }
  if (anyErrMsgChanged) {
    // Go 对 image_error_messages 执行顶层键整替，因此下发完整 11 键对象以保留未改动的自定义文案
    patch.image_error_messages = normalizedNextErrMsgs
  }

  const restartRequiredLabels = changedFields
    .filter((f) => f.restartRequired)
    .map((f) => f.label)

  return {
    patch,
    changedFields,
    dirtyCount: changedFields.length + invalidInputDirtyExtra,
    restartRequiredLabels,
  }
}

// ---------------------------------------------------------------------------
// 409 generation_conflict 脱敏差异比对与基于最新基线的安全合并
// ---------------------------------------------------------------------------

export interface SettingsConflictDiffItem {
  readonly key: string
  readonly label: string
  readonly baseValue: string
  readonly localValue: string
  readonly latestServerValue: string
  readonly status: 'both_changed' | 'local_only' | 'server_only'
}

export function buildSettingsConflictDiffs(
  draft: SettingsDraft,
  oldBaseline: SystemSettingsSnapshot,
  latestBaseline: SystemSettingsSnapshot,
): SettingsConflictDiffItem[] {
  const localDelta = buildSettingsDeltaPatch(draft, oldBaseline)
  const latestAsDraft = createSettingsDraftFromSnapshot(latestBaseline)
  const serverDelta = buildSettingsDeltaPatch(latestAsDraft, oldBaseline)

  const localMap = new Map(localDelta.changedFields.map((f) => [f.key, f]))
  const serverMap = new Map(serverDelta.changedFields.map((f) => [f.key, f]))

  const allKeys = new Set<string>([...localMap.keys(), ...serverMap.keys()])
  const diffs: SettingsConflictDiffItem[] = []

  for (const key of allKeys) {
    const local = localMap.get(key)
    const server = serverMap.get(key)
    if (local && server) {
      diffs.push({
        key,
        label: local.label,
        baseValue: local.oldDisplay,
        localValue: local.newDisplay,
        latestServerValue: server.newDisplay,
        status: 'both_changed',
      })
    } else if (local) {
      diffs.push({
        key,
        label: local.label,
        baseValue: local.oldDisplay,
        localValue: local.newDisplay,
        latestServerValue: local.oldDisplay,
        status: 'local_only',
      })
    } else if (server) {
      diffs.push({
        key,
        label: server.label,
        baseValue: server.oldDisplay,
        localValue: server.oldDisplay,
        latestServerValue: server.newDisplay,
        status: 'server_only',
      })
    }
  }

  return diffs
}

/**
 * 基于最新服务端基线重新应用本地改动：
 * - 管理员主动改动的字段保留本地草稿值；
 * - 管理员未触碰的字段采用服务端最新值，绝不以旧快照盲覆盖他人已提交更改。
 */
export function mergeDraftOntoLatestBaseline(
  draft: SettingsDraft,
  oldBaseline: SystemSettingsSnapshot,
  latestBaseline: SystemSettingsSnapshot,
): SettingsDraft {
  const changedKeySet = new Set(
    buildSettingsDeltaPatch(draft, oldBaseline).changedFields.map((f) => f.key),
  )
  const merged = createSettingsDraftFromSnapshot(latestBaseline)

  if (changedKeySet.has('base_url')) merged.baseUrl = draft.baseUrl
  if (changedKeySet.has('log_retention_days')) {
    merged.logRetentionDaysInput = draft.logRetentionDaysInput
  }
  if (changedKeySet.has('image_account_concurrency')) {
    merged.imageAccountConcurrencyInput = draft.imageAccountConcurrencyInput
  }
  if (changedKeySet.has('image_upscale_enabled')) {
    merged.imageUpscaleEnabled = draft.imageUpscaleEnabled
  }
  if (changedKeySet.has('image_upscale_engine')) {
    merged.imageUpscaleEngine = draft.imageUpscaleEngine
  }
  if (changedKeySet.has('auto_remove_invalid_accounts')) {
    merged.autoRemoveInvalidAccounts = draft.autoRemoveInvalidAccounts
  }
  if (changedKeySet.has('auto_remove_rate_limited_accounts')) {
    merged.autoRemoveRateLimitedAccounts = draft.autoRemoveRateLimitedAccounts
  }
  if (changedKeySet.has('log_levels')) merged.logLevels = [...draft.logLevels]
  if (changedKeySet.has('global_system_prompt')) {
    merged.globalSystemPrompt = draft.globalSystemPrompt
  }
  if (changedKeySet.has('sensitive_words')) {
    merged.sensitiveWordsText = draft.sensitiveWordsText
  }

  if (changedKeySet.has('image_model_name')) {
    merged.imageModelName = draft.imageModelName
  }
  if (changedKeySet.has('default_upstream_model_name')) {
    merged.defaultUpstreamModelName = draft.defaultUpstreamModelName
  }
  if (changedKeySet.has('image_codex_model')) {
    merged.imageCodexModel = draft.imageCodexModel
  }
  if (changedKeySet.has('image_codex_image_model')) {
    merged.imageCodexImageModel = draft.imageCodexImageModel
  }
  if (changedKeySet.has('image_codex_timeout_secs')) {
    merged.imageCodexTimeoutSecsInput = draft.imageCodexTimeoutSecsInput
  }
  if (changedKeySet.has('image_account_daily_limit')) {
    merged.imageAccountDailyLimitInput = draft.imageAccountDailyLimitInput
  }
  if (changedKeySet.has('channels.chatgpt.auto_remove_invalid')) {
    merged.chatgptAutoRemoveInvalid = draft.chatgptAutoRemoveInvalid
  }
  if (changedKeySet.has('channels.chatgpt.auto_remove_exhausted')) {
    merged.chatgptAutoRemoveExhausted = draft.chatgptAutoRemoveExhausted
  }
  if (changedKeySet.has('refresh_account_interval_minute')) {
    merged.chatgptProbeIntervalInput = draft.chatgptProbeIntervalInput
  }
  if (changedKeySet.has('image_poll_initial_wait_secs')) {
    merged.imagePollInitialWaitSecsInput = draft.imagePollInitialWaitSecsInput
  }
  if (changedKeySet.has('image_poll_interval_secs')) {
    merged.imagePollIntervalSecsInput = draft.imagePollIntervalSecsInput
  }
  if (changedKeySet.has('image_poll_timeout_secs')) {
    merged.imagePollTimeoutSecsInput = draft.imagePollTimeoutSecsInput
  }
  if (changedKeySet.has('image_stream_timeout_secs')) {
    merged.imageStreamTimeoutSecsInput = draft.imageStreamTimeoutSecsInput
  }
  if (changedKeySet.has('image_timeout_retry_secs')) {
    merged.imageTimeoutRetrySecsInput = draft.imageTimeoutRetrySecsInput
  }
  if (changedKeySet.has('image_settle_enabled')) {
    merged.imageSettleEnabled = draft.imageSettleEnabled
  }
  if (changedKeySet.has('image_settle_secs')) {
    merged.imageSettleSecsInput = draft.imageSettleSecsInput
  }
  if (changedKeySet.has('image_remove_conversation_after_result')) {
    merged.imageRemoveConversationAfterResult =
      draft.imageRemoveConversationAfterResult
  }

  for (const cid of ['vivify', 'igly'] as const) {
    if (changedKeySet.has(`channels.${cid}.enabled`)) {
      merged[cid].enabled = draft[cid].enabled
    }
    if (changedKeySet.has(`channels.${cid}.gen_timeout_sec`)) {
      merged[cid].genTimeoutSecInput = draft[cid].genTimeoutSecInput
    }
    if (changedKeySet.has(`channels.${cid}.poll_interval_sec`)) {
      merged[cid].pollIntervalSecInput = draft[cid].pollIntervalSecInput
    }
    if (changedKeySet.has(`channels.${cid}.retry_max_attempts`)) {
      merged[cid].retryMaxAttemptsInput = draft[cid].retryMaxAttemptsInput
    }
    if (changedKeySet.has(`channels.${cid}.default_model`)) {
      merged[cid].defaultModel = draft[cid].defaultModel
    }
    if (changedKeySet.has(`channels.${cid}.base_url`)) {
      merged[cid].baseUrl = draft[cid].baseUrl
    }
    if (changedKeySet.has(`channels.${cid}.credits_ttl_minutes`)) {
      merged[cid].creditsTtlMinutesInput = draft[cid].creditsTtlMinutesInput
    }
    if (changedKeySet.has(`channels.${cid}.auto_remove_invalid`)) {
      merged[cid].autoRemoveInvalid = draft[cid].autoRemoveInvalid
    }
    if (changedKeySet.has(`channels.${cid}.auto_remove_exhausted`)) {
      merged[cid].autoRemoveExhausted = draft[cid].autoRemoveExhausted
    }
    if (changedKeySet.has(`channels.${cid}.probe_interval_minutes`)) {
      merged[cid].probeIntervalMinutesInput =
        draft[cid].probeIntervalMinutesInput
    }
  }

  if (changedKeySet.has('image_error_friendly_enabled')) {
    merged.imageErrorFriendlyEnabled = draft.imageErrorFriendlyEnabled
  }
  for (const field of IMAGE_ERROR_MESSAGE_FIELDS) {
    if (changedKeySet.has(`image_error_messages.${field.key}`)) {
      merged.imageErrorMessages[field.key] = draft.imageErrorMessages[field.key]
    }
  }

  return merged
}

// ---------------------------------------------------------------------------
// 通用错误分类与安全幂等键
// ---------------------------------------------------------------------------

export interface ClassifiedSettingsError {
  readonly kind:
    | 'generation_conflict'
    | 'idempotency_conflict'
    | 'outcome_unknown'
    | 'validation'
    | 'unavailable'
    | 'error'
  readonly message: string
  readonly conflictGeneration: number | null
}

export function classifySettingsError(
  error: unknown,
  fallbackMessage: string,
): ClassifiedSettingsError {
  if (error instanceof ConsoleServiceError) {
    if (error.outcomeUnknown) {
      return {
        kind: 'outcome_unknown',
        message:
          error.message ||
          '请求超时或连接中断，未能确认是否已保存且未自动重发；请先刷新核对最新状态。',
        conflictGeneration: null,
      }
    }
    if (error.code === 'generation_conflict') {
      return {
        kind: 'generation_conflict',
        message:
          error.message ||
          '配置版本已更新（409 generation_conflict），已保留当前草稿，请核对最新差异后再决定操作。',
        conflictGeneration: error.conflictGeneration ?? null,
      }
    }
    if (error.code === 'idempotency_conflict') {
      return {
        kind: 'idempotency_conflict',
        message:
          error.message ||
          '幂等键已被不同请求参数占用（409 idempotency_conflict），请刷新核对当前状态。',
        conflictGeneration: null,
      }
    }
    if (error.kind === 'validation' || error.status === 400) {
      return {
        kind: 'validation',
        message: error.message || fallbackMessage,
        conflictGeneration: null,
      }
    }
    if (
      error.kind === 'unavailable' ||
      error.kind === 'maintenance' ||
      error.status === 503
    ) {
      return {
        kind: 'unavailable',
        message: error.message || fallbackMessage,
        conflictGeneration: null,
      }
    }
    return {
      kind: 'error',
      message: error.message || fallbackMessage,
      conflictGeneration: null,
    }
  }
  if (error instanceof Error && error.message) {
    return {
      kind: 'error',
      message: error.message,
      conflictGeneration: null,
    }
  }
  return {
    kind: 'error',
    message: fallbackMessage,
    conflictGeneration: null,
  }
}

export function createSettingsIdempotencyKey(scope = 'c06'): string {
  const safeScope = scope.replace(/[^a-z0-9_-]/gi, '').slice(0, 16) || 'c06'
  if (
    typeof crypto !== 'undefined' &&
    typeof crypto.randomUUID === 'function'
  ) {
    return `${safeScope}_${crypto.randomUUID().replace(/-/g, '').slice(0, 20)}`
  }
  return `${safeScope}_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 10)}`
}

export function formatStorageModeSummary(mode: 'local' | 'both' | 'webdav'): string {
  if (mode === 'both') return '本地 + WebDAV'
  if (mode === 'webdav') return '仅 WebDAV'
  return '仅本地'
}

export function formatRetentionDaysSummary(days: number): string {
  return days === 0 ? '永久保留' : `保留 ${days} 天`
}

// 导出内部解析 helper 供单测边界核对
export { parseIntOrFallback, parseNumOrFallback }

import type {
  AccountRouteLine,
  ModelCatalogLineItem,
  ModelCatalogLineStatus,
  ModelCatalogSnapshot,
  SystemSettingsSnapshot,
} from '@/contracts/console'
import type { AccountChannel } from '@/lib/routes'

export const API_KEY_PLACEHOLDER = '<YOUR_API_KEY>'
export const BASE_URL_PLACEHOLDER = '<YOUR_BASE_URL>'
export const CHATGPT_MODEL_PLACEHOLDER = '<CHATGPT_IMAGE_MODEL>'
export const DEFAULT_CHATGPT_IMAGE_MODEL = 'gpt-image-2.6'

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

export const DELETED_CHANNEL_IDS = [
  'firefly',
  'gptimage2',
  'elss',
  'tokshub',
] as const

/** 允许直接拼入文档示例的安全模型名正则（禁止 @ 及前导符号，防 curl -F 读文件或参数注入） */
export const SAFE_MODEL_NAME_REGEX = /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$/

/** 禁止拼入可执行 Shell/cURL 命令的控制字符与危险元字符 */
// eslint-disable-next-line no-control-regex
const UNSAFE_CONTROL_CHAR_REGEX = /[\u0000-\u001f\u007f]/
// eslint-disable-next-line no-control-regex
const UNSAFE_CONTROL_CHAR_GLOBAL_REGEX = /[\u0000-\u001f\u007f]/g
const UNSAFE_SHELL_URL_CHAR_REGEX = /[\s'"`$;|&<>\\(){}*?!~#]/
/** 路径段禁止出现 curl glob 方括号或百分号编码穿越 */
const UNSAFE_URL_PATH_CHAR_REGEX = /[[\]%]/

export interface ResolvedDocsBaseUrl {
  readonly effectiveBaseUrl: string
  readonly openAiBaseUrl: string
  readonly source: 'configured' | 'placeholder' | 'unsafe_fallback'
  readonly isUnsafe: boolean
  readonly warning: string | null
  readonly browserOriginReference: string | null
}

export interface ResolvedDocsChatGptModel {
  readonly model: string
  readonly source: 'settings' | 'catalog' | 'default' | 'unsafe_fallback'
  readonly isUnsafe: boolean
  readonly warning: string | null
}

export interface DocsExamplesBundle {
  readonly baseUrl: ResolvedDocsBaseUrl
  readonly chatGptModel: ResolvedDocsChatGptModel
  readonly authHeaderTemplate: string
  readonly modelsCurl: string
  readonly modelsResponseJson: string
  readonly generationB64Curl: string
  readonly generationB64ResponseJson: string
  readonly generationUrlCurl: string
  readonly generationUrlResponseJson: string
  readonly editMultipartCurl: string
  readonly editJsonCurl: string
  readonly editResponseJson: string
  readonly mediaOriginalCurl: string
  readonly mediaThumbnailCurl: string
  readonly errorEnvelopeJson: string
}

export interface DocsChannelLineView {
  readonly channelId: AccountChannel
  readonly lineId: AccountRouteLine
  readonly lineLabel: string
  readonly status: ModelCatalogLineStatus | 'fallback'
  readonly enabled: boolean
  readonly wired: boolean
  readonly configuredAccounts: number | null
  readonly availableAccounts: number | null
  readonly supportsImage: boolean
  readonly supportsEdit: boolean
}

export interface DocsChannelGroupView {
  readonly channelId: AccountChannel
  readonly name: string
  readonly subtitle: string
  readonly supportsImage: boolean
  readonly supportsEdit: boolean
  readonly editSummary: string
  readonly lines: readonly DocsChannelLineView[]
  readonly models: readonly string[]
}

/** 校验给定模型名是否满足安全字符集要求 */
export function isSafeModelName(raw: string | null | undefined): boolean {
  if (typeof raw !== 'string') {
    return false
  }
  if (UNSAFE_CONTROL_CHAR_REGEX.test(raw)) {
    return false
  }
  const trimmed = raw.trim()
  if (!trimmed) {
    return false
  }
  return SAFE_MODEL_NAME_REGEX.test(trimmed)
}

/**
 * 清洗并提取本机浏览器访问源（仅保留 scheme + host + port，绝不附加任何管理台静态路由前缀如 `/jovemage`）。
 */
export function resolveBrowserOriginReference(
  rawOrigin?: string | null,
): string | null {
  const candidate =
    rawOrigin !== undefined
      ? rawOrigin
      : typeof window !== 'undefined' && window.location?.origin
        ? window.location.origin
        : null

  if (!candidate || candidate === 'null') {
    return null
  }
  if (UNSAFE_CONTROL_CHAR_REGEX.test(candidate)) {
    return null
  }
  const trimmed = candidate.trim()
  if (!trimmed || UNSAFE_SHELL_URL_CHAR_REGEX.test(trimmed)) {
    return null
  }
  try {
    const parsed = new URL(trimmed)
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
      return null
    }
    if (!parsed.hostname || parsed.username || parsed.password) {
      return null
    }
    const origin = parsed.origin.replace(/\/+$/, '')
    if (
      !origin ||
      origin === 'null' ||
      UNSAFE_CONTROL_CHAR_REGEX.test(origin) ||
      UNSAFE_SHELL_URL_CHAR_REGEX.test(origin)
    ) {
      return null
    }
    return origin
  } catch {
    return null
  }
}

/**
 * 校验并解析管理员配置的对外 `base_url`：
 * - 未配置时使用安全占位 `<YOUR_BASE_URL>`，并单独提供本机浏览器 `origin` 仅作参考；
 * - 已配置时严格校验 `http://` / `https://`、无凭据、无 query/hash、无控制字符与危险 Shell 字符，并去除末尾 `/`；
 * - 任一校验不通过时绝不拼入可执行 cURL，回退 `<YOUR_BASE_URL>` 并返回中文安全告警。
 */
export function resolveDocsBaseUrl(
  configuredBaseUrl?: string | null,
  browserOrigin?: string | null,
): ResolvedDocsBaseUrl {
  const browserOriginReference = resolveBrowserOriginReference(browserOrigin)

  if (configuredBaseUrl == null || configuredBaseUrl === '') {
    return {
      effectiveBaseUrl: BASE_URL_PLACEHOLDER,
      openAiBaseUrl: `${BASE_URL_PLACEHOLDER}/v1`,
      source: 'placeholder',
      isUnsafe: false,
      warning: null,
      browserOriginReference,
    }
  }

  // 先检查原始字符串中的控制字符（如 \n / \r / \0），防止首尾换行在 trim 后被掩盖
  if (UNSAFE_CONTROL_CHAR_REGEX.test(configuredBaseUrl)) {
    return {
      effectiveBaseUrl: BASE_URL_PLACEHOLDER,
      openAiBaseUrl: `${BASE_URL_PLACEHOLDER}/v1`,
      source: 'unsafe_fallback',
      isUnsafe: true,
      warning:
        '检测到基础配置中的 base_url 包含换行或控制字符，示例已安全回退为 <YOUR_BASE_URL>，请前往「基础配置」核对对外地址。',
      browserOriginReference,
    }
  }

  const trimmed = configuredBaseUrl.trim()
  if (trimmed === '') {
    return {
      effectiveBaseUrl: BASE_URL_PLACEHOLDER,
      openAiBaseUrl: `${BASE_URL_PLACEHOLDER}/v1`,
      source: 'placeholder',
      isUnsafe: false,
      warning: null,
      browserOriginReference,
    }
  }

  if (UNSAFE_SHELL_URL_CHAR_REGEX.test(trimmed)) {
    return {
      effectiveBaseUrl: BASE_URL_PLACEHOLDER,
      openAiBaseUrl: `${BASE_URL_PLACEHOLDER}/v1`,
      source: 'unsafe_fallback',
      isUnsafe: true,
      warning:
        '检测到基础配置中的 base_url 包含空白或危险 Shell 字符，示例已安全回退为 <YOUR_BASE_URL>，未拼入可执行命令。',
      browserOriginReference,
    }
  }

  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    return {
      effectiveBaseUrl: BASE_URL_PLACEHOLDER,
      openAiBaseUrl: `${BASE_URL_PLACEHOLDER}/v1`,
      source: 'unsafe_fallback',
      isUnsafe: true,
      warning:
        '检测到基础配置中的 base_url 不是合法的 http:// 或 https:// 地址，示例已安全回退为 <YOUR_BASE_URL>。',
      browserOriginReference,
    }
  }

  if (
    (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') ||
    !parsed.hostname ||
    parsed.username !== '' ||
    parsed.password !== '' ||
    parsed.search !== '' ||
    parsed.hash !== ''
  ) {
    return {
      effectiveBaseUrl: BASE_URL_PLACEHOLDER,
      openAiBaseUrl: `${BASE_URL_PLACEHOLDER}/v1`,
      source: 'unsafe_fallback',
      isUnsafe: true,
      warning:
        '基础配置中的 base_url 必须为不含凭据、查询参数与锚点的 http:// 或 https:// 地址，示例已安全回退为 <YOUR_BASE_URL>。',
      browserOriginReference,
    }
  }

  // 校验原始路径与解析后 pathname，拒绝 curl glob（[ / ]）、% 编码与 . / .. 路径穿越段，
  // 同时允许 authority 中的合法 IPv6 字面量（如 http://[::1]:7860）与合法固定前缀路径。
  const schemeSepIdx = trimmed.indexOf('://')
  const authorityAndPath =
    schemeSepIdx >= 0 ? trimmed.slice(schemeSepIdx + 3) : ''
  const pathStartIdx = authorityAndPath.indexOf('/')
  const rawPath = pathStartIdx >= 0 ? authorityAndPath.slice(pathStartIdx) : ''
  const rawPathNoTrailing = rawPath.replace(/\/+$/, '')
  const hasDotSegment = rawPathNoTrailing
    .split('/')
    .some((segment) => segment === '.' || segment === '..')

  if (
    hasDotSegment ||
    UNSAFE_URL_PATH_CHAR_REGEX.test(rawPath) ||
    UNSAFE_URL_PATH_CHAR_REGEX.test(parsed.pathname)
  ) {
    return {
      effectiveBaseUrl: BASE_URL_PLACEHOLDER,
      openAiBaseUrl: `${BASE_URL_PLACEHOLDER}/v1`,
      source: 'unsafe_fallback',
      isUnsafe: true,
      warning:
        '基础配置中的 base_url 路径包含不安全字符（如方括号、百分号编码或点段穿越），示例已安全回退为 <YOUR_BASE_URL>。',
      browserOriginReference,
    }
  }

  const cleanPathname = parsed.pathname.replace(/\/+$/, '')
  const normalized = `${parsed.origin}${cleanPathname}`
  if (
    !normalized ||
    parsed.origin === 'null' ||
    UNSAFE_SHELL_URL_CHAR_REGEX.test(normalized)
  ) {
    return {
      effectiveBaseUrl: BASE_URL_PLACEHOLDER,
      openAiBaseUrl: `${BASE_URL_PLACEHOLDER}/v1`,
      source: 'unsafe_fallback',
      isUnsafe: true,
      warning:
        '基础配置中的 base_url 格式异常，示例已安全回退为 <YOUR_BASE_URL>。',
      browserOriginReference,
    }
  }

  return {
    effectiveBaseUrl: normalized,
    openAiBaseUrl: `${normalized}/v1`,
    source: 'configured',
    isUnsafe: false,
    warning: null,
    browserOriginReference,
  }
}

/**
 * 解析当前文档示例使用的 ChatGPT 对外图片模型名：
 * 1. 优先读取 `settings.imageModelName`；
 * 2. 其次读取 `modelCatalog` 中 ChatGPT 线路模型；
 * 3. 未配置时默认 `gpt-image-2.6`；
 * 4. 任何包含非法或危险 Shell 字符的模型名一律回退 `<CHATGPT_IMAGE_MODEL>` 并提示检查配置。
 */
export function resolveDocsChatGptModel(
  settings?: Pick<SystemSettingsSnapshot, 'imageModelName'> | null,
  modelCatalog?: Pick<ModelCatalogSnapshot, 'lines'> | null,
): ResolvedDocsChatGptModel {
  const configuredRaw = settings?.imageModelName
  if (typeof configuredRaw === 'string' && configuredRaw.length > 0) {
    if (UNSAFE_CONTROL_CHAR_REGEX.test(configuredRaw)) {
      return {
        model: CHATGPT_MODEL_PLACEHOLDER,
        source: 'unsafe_fallback',
        isUnsafe: true,
        warning:
          '检测到 ChatGPT 生图模型名包含换行或控制字符，示例已回退为 <CHATGPT_IMAGE_MODEL>，请前往「渠道设置 → ChatGPT」检查配置。',
      }
    }
    const trimmed = configuredRaw.trim()
    if (trimmed !== '') {
      if (!SAFE_MODEL_NAME_REGEX.test(trimmed)) {
        return {
          model: CHATGPT_MODEL_PLACEHOLDER,
          source: 'unsafe_fallback',
          isUnsafe: true,
          warning:
            '检测到 ChatGPT 生图模型名包含非常规或危险字符，示例已回退为 <CHATGPT_IMAGE_MODEL>，请前往「渠道设置 → ChatGPT」检查配置。',
        }
      }
      return {
        model: trimmed,
        source: 'settings',
        isUnsafe: false,
        warning: null,
      }
    }
  }

  const catalogChatGptModel = modelCatalog?.lines?.find(
    (line) => line.channelId === 'chatgpt' && line.models.length > 0,
  )?.models[0]

  if (typeof catalogChatGptModel === 'string' && catalogChatGptModel.length > 0) {
    if (
      UNSAFE_CONTROL_CHAR_REGEX.test(catalogChatGptModel) ||
      !SAFE_MODEL_NAME_REGEX.test(catalogChatGptModel.trim())
    ) {
      return {
        model: CHATGPT_MODEL_PLACEHOLDER,
        source: 'unsafe_fallback',
        isUnsafe: true,
        warning:
          '检测到模型目录中的 ChatGPT 模型名包含非法字符，示例已回退为 <CHATGPT_IMAGE_MODEL>，请检查 ChatGPT 渠道配置。',
      }
    }
    return {
      model: catalogChatGptModel.trim(),
      source: 'catalog',
      isUnsafe: false,
      warning: null,
    }
  }

  return {
    model: DEFAULT_CHATGPT_IMAGE_MODEL,
    source: 'default',
    isUnsafe: false,
    warning: null,
  }
}

/**
 * POSIX Shell 单引号安全转义（过滤 \r 及非换行控制字符，并将单引号替换为 `'\''`，确保 `$`、反引号、双引号与反斜杠在 Shell 中保持字面量）。
 */
export function escapeShellSingleQuoted(value: string): string {
  const sanitized = value.replace(
    // eslint-disable-next-line no-control-regex
    /[\u0000-\u0008\u000b-\u001f\u007f]/g,
    '',
  )
  return `'${sanitized.replace(/'/g, "'\\''")}'`
}

/**
 * POSIX Shell 双引号安全转义（用于 URL 或展示友好的双引号参数，转义 `\`、`"`、`$`、反引号与 `!` 防止历史展开）。
 */
export function escapeShellDoubleQuoted(value: string): string {
  const sanitized = value.replace(UNSAFE_CONTROL_CHAR_GLOBAL_REGEX, '')
  const escaped = sanitized.replace(/([\\"$`!])/g, '\\$1')
  return `"${escaped}"`
}

/** 构造完整 `/docs` 只读示例集合，所有 JSON 载荷均由 `JSON.stringify` 序列化，严禁包含任何真实凭据 */
export function buildDocsExamples(options: {
  readonly settings?: Pick<
    SystemSettingsSnapshot,
    'baseUrl' | 'imageModelName'
  > | null
  readonly modelCatalog?: Pick<ModelCatalogSnapshot, 'lines'> | null
  readonly browserOrigin?: string | null
}): DocsExamplesBundle {
  const baseUrl = resolveDocsBaseUrl(
    options.settings?.baseUrl,
    options.browserOrigin,
  )
  const chatGptModel = resolveDocsChatGptModel(
    options.settings,
    options.modelCatalog,
  )
  const model = chatGptModel.model
  const origin = baseUrl.effectiveBaseUrl
  const authHeaderTemplate = `Authorization: Bearer ${API_KEY_PLACEHOLDER}`

  const modelsCurl = [
    `curl -X GET ${escapeShellDoubleQuoted(`${origin}/v1/models`)} \\`,
    `  -H ${escapeShellDoubleQuoted(authHeaderTemplate)}`,
  ].join('\n')

  const modelsResponseJson = JSON.stringify(
    {
      object: 'list',
      data: [
        {
          id: model,
          object: 'model',
          created: 0,
          owned_by: 'chatgpt2api',
          permission: [],
          root: model,
          parent: null,
        },
        {
          id: FALLBACK_VIVIFY_IMAGE_MODELS[0],
          object: 'model',
          created: 0,
          owned_by: 'vivify',
          permission: [],
          root: FALLBACK_VIVIFY_IMAGE_MODELS[0],
          parent: null,
        },
        {
          id: FALLBACK_IGLY_IMAGE_MODELS[5],
          object: 'model',
          created: 0,
          owned_by: 'igly',
          permission: [],
          root: FALLBACK_IGLY_IMAGE_MODELS[5],
          parent: null,
        },
      ],
    },
    null,
    2,
  )

  const generationB64Payload = JSON.stringify(
    {
      model,
      prompt:
        'minimal architectural poster on warm kraft paper, soft studio daylight',
      n: 1,
      size: '1024x1024',
      quality: 'high',
      response_format: 'b64_json',
    },
    null,
    2,
  )

  const generationB64Curl = [
    `curl -X POST ${escapeShellDoubleQuoted(`${origin}/v1/images/generations`)} \\`,
    `  -H "Content-Type: application/json" \\`,
    `  -H ${escapeShellDoubleQuoted(authHeaderTemplate)} \\`,
    `  -H "Idempotency-Key: gen-20260101-001" \\`,
    `  -d ${escapeShellSingleQuoted(generationB64Payload)}`,
  ].join('\n')

  const generationB64ResponseJson = JSON.stringify(
    {
      created: 1735689600,
      data: [
        {
          b64_json: '<BASE64_ENCODED_PNG_BYTES>',
        },
      ],
    },
    null,
    2,
  )

  const generationUrlPayload = JSON.stringify(
    {
      model,
      prompt:
        'minimal architectural poster on warm kraft paper, soft studio daylight',
      n: 1,
      size: '1024x1024',
      response_format: 'url',
    },
    null,
    2,
  )

  const generationUrlCurl = [
    `curl -X POST ${escapeShellDoubleQuoted(`${origin}/v1/images/generations`)} \\`,
    `  -H "Content-Type: application/json" \\`,
    `  -H ${escapeShellDoubleQuoted(authHeaderTemplate)} \\`,
    `  -H "Idempotency-Key: gen-20260101-002" \\`,
    `  -d ${escapeShellSingleQuoted(generationUrlPayload)}`,
  ].join('\n')

  const generationUrlResponseJson = JSON.stringify(
    {
      created: 1735689600,
      data: [
        {
          url: `${origin}/images/2026/01/02/example-image.png`,
        },
      ],
    },
    null,
    2,
  )

  const editMultipartCurl = [
    `curl -X POST ${escapeShellDoubleQuoted(`${origin}/v1/images/edits`)} \\`,
    `  -H ${escapeShellDoubleQuoted(authHeaderTemplate)} \\`,
    `  -H "Idempotency-Key: edit-20260101-001" \\`,
    `  --form-string ${escapeShellSingleQuoted(`model=${model}`)} \\`,
    `  --form-string ${escapeShellSingleQuoted('prompt=保留主体轮廓，调整为柔和自然光影')} \\`,
    `  --form-string 'n=1' \\`,
    `  --form-string 'response_format=b64_json' \\`,
    `  -F 'image[]=@reference-1.png' \\`,
    `  -F 'image[]=@reference-2.png' \\`,
    `  -F 'mask=@mask.png'`,
  ].join('\n')

  const editJsonPayload = JSON.stringify(
    {
      model,
      prompt: '保留主体轮廓，调整为柔和自然光影',
      n: 1,
      response_format: 'url',
      images: [
        'data:image/png;base64,<BASE64_REFERENCE_1>',
        'data:image/png;base64,<BASE64_REFERENCE_2>',
      ],
      mask: 'data:image/png;base64,<BASE64_MASK_PNG>',
    },
    null,
    2,
  )

  const editJsonCurl = [
    `curl -X POST ${escapeShellDoubleQuoted(`${origin}/v1/images/edits`)} \\`,
    `  -H "Content-Type: application/json" \\`,
    `  -H ${escapeShellDoubleQuoted(authHeaderTemplate)} \\`,
    `  -H "Idempotency-Key: edit-20260101-002" \\`,
    `  -d ${escapeShellSingleQuoted(editJsonPayload)}`,
  ].join('\n')

  const editResponseJson = JSON.stringify(
    {
      created: 1735689600,
      data: [
        {
          url: `${origin}/images/2026/01/02/edited-image.png`,
        },
      ],
    },
    null,
    2,
  )

  const mediaOriginalCurl = [
    `curl -X GET ${escapeShellDoubleQuoted(`${origin}/images/2026/01/02/example-image.png`)} \\`,
    `  -H ${escapeShellDoubleQuoted(authHeaderTemplate)} \\`,
    `  --output example-image.png`,
  ].join('\n')

  const mediaThumbnailCurl = [
    `curl -X GET ${escapeShellDoubleQuoted(`${origin}/image-thumbnails/2026/01/02/example-image.png`)} \\`,
    `  -H ${escapeShellDoubleQuoted(authHeaderTemplate)} \\`,
    `  --output example-image-thumb.png`,
  ].join('\n')

  const errorEnvelopeJson = JSON.stringify(
    {
      error: {
        message:
          'model "vivify-gpt-image-2" on channel "vivify" does not support image editing or reference images',
        type: 'invalid_request_error',
        param: null,
        code: 'unsupported_operation',
      },
    },
    null,
    2,
  )

  return {
    baseUrl,
    chatGptModel,
    authHeaderTemplate,
    modelsCurl,
    modelsResponseJson,
    generationB64Curl,
    generationB64ResponseJson,
    generationUrlCurl,
    generationUrlResponseJson,
    editMultipartCurl,
    editJsonCurl,
    editResponseJson,
    mediaOriginalCurl,
    mediaThumbnailCurl,
    errorEnvelopeJson,
  }
}

function findCatalogLine(
  catalog: Pick<ModelCatalogSnapshot, 'lines'> | null | undefined,
  channelId: AccountChannel,
  lineId: AccountRouteLine,
): ModelCatalogLineItem | undefined {
  return catalog?.lines?.find(
    (line) => line.channelId === channelId && line.lineId === lineId,
  )
}

function toLineView(
  channelId: AccountChannel,
  lineId: AccountRouteLine,
  lineLabel: string,
  supportsEdit: boolean,
  live?: ModelCatalogLineItem,
): DocsChannelLineView {
  if (!live) {
    return {
      channelId,
      lineId,
      lineLabel,
      status: 'fallback',
      enabled: true,
      wired: true,
      configuredAccounts: null,
      availableAccounts: null,
      supportsImage: true,
      supportsEdit,
    }
  }
  return {
    channelId,
    lineId,
    lineLabel,
    status: live.status,
    enabled: live.enabled,
    wired: live.wired,
    configuredAccounts: live.configuredAccounts,
    availableAccounts: live.availableAccounts,
    supportsImage: live.supportsImage,
    supportsEdit: live.supportsEdit,
  }
}

function filterSafeModels(
  liveModels: readonly string[] | undefined,
  fallback: readonly string[],
): string[] {
  const safeLive = (liveModels ?? [])
    .map((item) => item.trim())
    .filter((item) => isSafeModelName(item))
  if (safeLive.length > 0) {
    return Array.from(new Set(safeLive))
  }
  return [...fallback]
}

/** 构造 3 渠道 / 4 线路模型目录展示数据，自动融合实时 `ModelCatalogSnapshot` 状态与降级参考模型 */
export function buildChannelDirectoryView(
  modelCatalog: Pick<ModelCatalogSnapshot, 'lines'> | null | undefined,
  chatGptModel: ResolvedDocsChatGptModel,
): DocsChannelGroupView[] {
  const chatWeb = findCatalogLine(modelCatalog, 'chatgpt', 'web')
  const chatCodex = findCatalogLine(modelCatalog, 'chatgpt', 'codex')
  const vivifyLine = findCatalogLine(modelCatalog, 'vivify', 'vivify')
  const iglyLine = findCatalogLine(modelCatalog, 'igly', 'igly')

  const chatGptModels = [chatGptModel.model]
  const vivifyModels = filterSafeModels(
    vivifyLine?.models,
    FALLBACK_VIVIFY_IMAGE_MODELS,
  )
  const iglyModels = filterSafeModels(
    iglyLine?.models,
    FALLBACK_IGLY_IMAGE_MODELS,
  )

  return [
    {
      channelId: 'chatgpt',
      name: 'ChatGPT',
      subtitle:
        '按账号 JWT client_id 自动识别 Web / Codex，可按 API 密钥 allowed_routes 自动分流或限定单线路；Codex 编辑内嵌参考图豁免上传冷却。',
      supportsImage: true,
      supportsEdit: true,
      editSummary: '支持文生图与参考图编辑（多参考图 + PNG Alpha 蒙版）',
      lines: [
        toLineView('chatgpt', 'web', 'Web 线路', true, chatWeb),
        toLineView('chatgpt', 'codex', 'Codex 线路', true, chatCodex),
      ],
      models: chatGptModels,
    },
    {
      channelId: 'vivify',
      name: 'Vivify',
      subtitle:
        '8 款 vivify-* 图片模型，支持文生图、轮询与积分探测；不支持参考图编辑。',
      supportsImage: true,
      supportsEdit: false,
      editSummary: '仅支持文生图（调用编辑接口直接返回 400 unsupported_operation 且零出站）',
      lines: [toLineView('vivify', 'vivify', 'Vivify 线路', false, vivifyLine)],
      models: vivifyModels,
    },
    {
      channelId: 'igly',
      name: 'igly',
      subtitle:
        '8 款 igly-* 图片模型，支持同步/排队文生图与 tRPC 积分探测；不支持参考图编辑。',
      supportsImage: true,
      supportsEdit: false,
      editSummary: '仅支持文生图（调用编辑接口直接返回 400 unsupported_operation 且零出站）',
      lines: [toLineView('igly', 'igly', 'igly 线路', false, iglyLine)],
      models: iglyModels,
    },
  ]
}

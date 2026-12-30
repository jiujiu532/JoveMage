/**
 * 管理员单图诊断前端前置输入校验纯函数模块（F4 `design.md §5`）。
 *
 * 与 Go `internal/media/input_validate.go`、`internal/httpapi/images.go`、
 * `internal/httpapi/diagnostics.go` 与 `internal/channels/chatgpt/mask.go` 默认限制严格对齐：
 * - 1–16 张参考图；单文件 ≤10 MiB；参考图+蒙版总字节 ≤25 MiB；multipart 估算总请求体 ≤36 MiB；
 * - 单边 ≤8192 px；单图总像素 ≤36,000,000；非空 prompt UTF-8 字节 ≤32 KiB；
 * - 仅允许 MIME：`image/png`、`image/jpeg`、`image/gif`、`image/webp`；
 * - 仅 `chatgpt` 支持 `edit`，`vivify`/`igly` 编辑在发请求前直接拦截并说明原因；
 * - 蒙版（若提供）必须为可解码受支持图片且宽高严格等于首张参考图 `images[0]`（首图更换或排序变化后必须重验）。
 */

export const DIAGNOSTIC_MIN_EDIT_IMAGES = 1
export const DIAGNOSTIC_MAX_EDIT_IMAGES = 16
export const DIAGNOSTIC_MAX_SINGLE_IMAGE_BYTES = 10 * 1024 * 1024 // 10 MiB
export const DIAGNOSTIC_MAX_TOTAL_IMAGE_BYTES = 25 * 1024 * 1024 // 25 MiB
export const DIAGNOSTIC_MAX_MULTIPART_BODY_BYTES = 36 * 1024 * 1024 // 36 MiB
export const DIAGNOSTIC_MAX_IMAGE_DIMENSION = 8192
export const DIAGNOSTIC_MAX_IMAGE_PIXELS = 36_000_000
export const DIAGNOSTIC_MAX_PROMPT_UTF8_BYTES = 32 * 1024 // 32 KiB
export const DIAGNOSTIC_MAX_OPTION_STRING_BYTES = 64

export const DIAGNOSTIC_ALLOWED_IMAGE_MIME_TYPES = [
  'image/png',
  'image/jpeg',
  'image/gif',
  'image/webp',
] as const
export type DiagnosticAllowedImageMimeType =
  (typeof DIAGNOSTIC_ALLOWED_IMAGE_MIME_TYPES)[number]

export const DIAGNOSTIC_CANONICAL_CHANNELS = [
  'chatgpt',
  'vivify',
  'igly',
] as const
export type DiagnosticChannelId = (typeof DIAGNOSTIC_CANONICAL_CHANNELS)[number]
export type DiagnosticOperation = 'generate' | 'edit'
export type DiagnosticResponseFormat = 'b64_json' | 'url'

const ALLOWED_MIME_SET: ReadonlySet<string> = new Set(
  DIAGNOSTIC_ALLOWED_IMAGE_MIME_TYPES,
)
const CANONICAL_CHANNEL_SET: ReadonlySet<string> = new Set(
  DIAGNOSTIC_CANONICAL_CHANNELS,
)

const MULTIPART_FILE_PART_OVERHEAD_BYTES = 256
const MULTIPART_FORM_BASE_OVERHEAD_BYTES = 1024

export interface DiagnosticValidationIssue {
  readonly field:
    | 'channelId'
    | 'model'
    | 'operation'
    | 'prompt'
    | 'confirmQuotaConsumption'
    | 'n'
    | 'size'
    | 'quality'
    | 'responseFormat'
    | 'images'
    | 'mask'
  readonly code: string
  readonly message: string
  /** 若错误定位到具体参考图，记录 0-based 索引 */
  readonly index?: number
}

export interface DiagnosticPromptValidationResult {
  readonly valid: boolean
  readonly trimmedPrompt: string
  readonly byteLength: number
  readonly issue?: DiagnosticValidationIssue
}

export interface DiagnosticImageCandidate {
  readonly name?: string
  readonly size: number
  readonly type?: string
  readonly width?: number | null
  readonly height?: number | null
  readonly decodeError?: string | null
}

export interface ValidateDiagnosticEditFilesInput {
  readonly images: readonly DiagnosticImageCandidate[]
  readonly mask?: DiagnosticImageCandidate | null
  /** 可选：其他表单字段（如 prompt、model、size 等）的 UTF-8 字节开销，用于估算 multipart 总请求体 */
  readonly extraFieldBytes?: number
}

export interface DiagnosticEditFilesValidationResult {
  readonly valid: boolean
  readonly errors: readonly DiagnosticValidationIssue[]
  readonly totalImageBytes: number
  readonly estimatedMultipartBytes: number
}

export interface ValidateDiagnosticSubmissionInput {
  readonly channelId: string | null | undefined
  readonly model: string | null | undefined
  readonly operation: string | null | undefined
  readonly prompt: string | null | undefined
  readonly confirmQuotaConsumption: boolean
  readonly n?: number
  readonly size?: string | null
  readonly quality?: string | null
  readonly responseFormat?: string | null
  readonly images?: readonly DiagnosticImageCandidate[]
  readonly mask?: DiagnosticImageCandidate | null
  /** 可选：来自实时 `/api/channels` 的编辑能力标志，未传时默认仅 `chatgpt` 支持编辑 */
  readonly channelSupportsEdit?: boolean
  /** 可选：来自实时目录/渠道状态的启用标志 */
  readonly channelEnabled?: boolean
}

export interface DiagnosticSubmissionValidationResult {
  readonly valid: boolean
  readonly errors: readonly DiagnosticValidationIssue[]
  readonly promptByteLength: number
  readonly totalImageBytes: number
  readonly estimatedMultipartBytes: number
}

const utf8Encoder = new TextEncoder()

/**
 * 计算字符串的精确 UTF-8 字节长度。
 */
export function getUtf8ByteLength(text: string): number {
  if (typeof text !== 'string' || text.length === 0) return 0
  return utf8Encoder.encode(text).byteLength
}

/**
 * 判断渠道默认是否支持参考图编辑（仅 `chatgpt` 支持，Vivify/igly 仅支持文生图）。
 */
export function isDiagnosticChannelEditSupported(
  channelId: string | null | undefined,
): boolean {
  return String(channelId ?? '').trim().toLowerCase() === 'chatgpt'
}

/**
 * 校验单图诊断 MIME 类型是否在后端允许的 4 种光栅图白名单内。
 */
export function isAllowedDiagnosticImageMime(
  mimeType: string | null | undefined,
): mimeType is DiagnosticAllowedImageMimeType {
  const normalized = String(mimeType ?? '').trim().toLowerCase()
  return ALLOWED_MIME_SET.has(normalized)
}

function isPositiveInteger(value: unknown): value is number {
  return (
    typeof value === 'number' &&
    Number.isFinite(value) &&
    Number.isInteger(value) &&
    value > 0
  )
}

function formatMiB(bytes: number): string {
  return `${(bytes / (1024 * 1024)).toFixed(2)} MiB`
}

/**
 * 估算编辑模式 `multipart/form-data` 请求体总字节数（文件载荷 + 分界线/头部 + 文本字段开销）。
 */
export function estimateDiagnosticMultipartBodyBytes(
  input: ValidateDiagnosticEditFilesInput,
): number {
  let total =
    MULTIPART_FORM_BASE_OVERHEAD_BYTES +
    Math.max(0, Math.trunc(input.extraFieldBytes ?? 0))

  for (const img of input.images) {
    const fileBytes =
      Number.isFinite(img.size) && img.size > 0 ? Math.trunc(img.size) : 0
    total +=
      fileBytes +
      MULTIPART_FILE_PART_OVERHEAD_BYTES +
      getUtf8ByteLength(img.name ?? 'image.png')
  }

  if (input.mask) {
    const maskBytes =
      Number.isFinite(input.mask.size) && input.mask.size > 0
        ? Math.trunc(input.mask.size)
        : 0
    total +=
      maskBytes +
      MULTIPART_FILE_PART_OVERHEAD_BYTES +
      getUtf8ByteLength(input.mask.name ?? 'mask.png')
  }

  return total
}

/**
 * 校验单图诊断提示词（非空且去除首尾空白后 UTF-8 字节长度不超过 32 KiB）。
 */
export function validateDiagnosticPrompt(
  rawPrompt: string | null | undefined,
): DiagnosticPromptValidationResult {
  const trimmedPrompt = String(rawPrompt ?? '').trim()
  const byteLength = getUtf8ByteLength(trimmedPrompt)

  if (!trimmedPrompt) {
    return {
      valid: false,
      trimmedPrompt: '',
      byteLength: 0,
      issue: {
        field: 'prompt',
        code: 'prompt_required',
        message: '请输入非空提示词（prompt）',
      },
    }
  }

  if (byteLength > DIAGNOSTIC_MAX_PROMPT_UTF8_BYTES) {
    return {
      valid: false,
      trimmedPrompt,
      byteLength,
      issue: {
        field: 'prompt',
        code: 'prompt_too_long',
        message: `提示词 UTF-8 长度（${byteLength} 字节）超过上限 ${DIAGNOSTIC_MAX_PROMPT_UTF8_BYTES} 字节（32 KiB）`,
      },
    }
  }

  return {
    valid: true,
    trimmedPrompt,
    byteLength,
  }
}

/**
 * 校验单图编辑模式的参考图列表（保序 1–16 张）与可选首图蒙版：
 * - 单文件大小 ≤10 MiB、MIME 限 PNG/JPEG/GIF/WebP、单边 ≤8192 px、单图总像素 ≤36,000,000；
 * - 参考图 + 蒙版合计 ≤25 MiB、估算 multipart 总请求体 ≤36 MiB；
 * - 若提供蒙版，必须可解码且宽高严格匹配首张参考图 `images[0]`。
 */
export function validateDiagnosticEditFiles(
  input: ValidateDiagnosticEditFilesInput,
): DiagnosticEditFilesValidationResult {
  const errors: DiagnosticValidationIssue[] = []
  const images = input.images ?? []
  const mask = input.mask ?? null

  if (images.length < DIAGNOSTIC_MIN_EDIT_IMAGES) {
    errors.push({
      field: 'images',
      code: 'missing_image',
      message: '编辑模式至少需要上传 1 张参考图',
    })
  } else if (images.length > DIAGNOSTIC_MAX_EDIT_IMAGES) {
    errors.push({
      field: 'images',
      code: 'too_many_images',
      message: `参考图数量（${images.length} 张）超过上限 ${DIAGNOSTIC_MAX_EDIT_IMAGES} 张`,
    })
  }

  let totalImageBytes = 0

  for (let idx = 0; idx < images.length; idx += 1) {
    const img = images[idx]
    if (!img) continue
    const label = img.name
      ? `参考图 #${idx + 1}（${img.name}）`
      : `参考图 #${idx + 1}`

    if (!Number.isFinite(img.size) || img.size <= 0) {
      errors.push({
        field: 'images',
        index: idx,
        code: 'empty_image',
        message: `${label} 文件为空`,
      })
    } else {
      totalImageBytes += Math.trunc(img.size)
      if (img.size > DIAGNOSTIC_MAX_SINGLE_IMAGE_BYTES) {
        errors.push({
          field: 'images',
          index: idx,
          code: 'single_image_too_large',
          message: `${label} 体积（${formatMiB(img.size)}）超过单文件上限 10 MiB`,
        })
      }
    }

    if (!isAllowedDiagnosticImageMime(img.type)) {
      errors.push({
        field: 'images',
        index: idx,
        code: 'unsupported_mime',
        message: `${label} 格式不受支持，仅允许 PNG、JPEG、GIF 或 WebP`,
      })
    }

    if (img.decodeError) {
      errors.push({
        field: 'images',
        index: idx,
        code: 'undecodable_image',
        message: `${label} 无法解码为有效图片：${img.decodeError}`,
      })
    } else if (img.width !== undefined || img.height !== undefined) {
      if (!isPositiveInteger(img.width) || !isPositiveInteger(img.height)) {
        errors.push({
          field: 'images',
          index: idx,
          code: 'invalid_dimensions',
          message: `${label} 像素尺寸无效`,
        })
      } else {
        if (
          img.width > DIAGNOSTIC_MAX_IMAGE_DIMENSION ||
          img.height > DIAGNOSTIC_MAX_IMAGE_DIMENSION
        ) {
          errors.push({
            field: 'images',
            index: idx,
            code: 'dimension_exceeded',
            message: `${label} 尺寸（${img.width}×${img.height}）超过单边上限 ${DIAGNOSTIC_MAX_IMAGE_DIMENSION} px`,
          })
        }
        const pixels = img.width * img.height
        if (pixels > DIAGNOSTIC_MAX_IMAGE_PIXELS) {
          errors.push({
            field: 'images',
            index: idx,
            code: 'pixels_exceeded',
            message: `${label} 总像素（${pixels.toLocaleString('en-US')}）超过上限 ${DIAGNOSTIC_MAX_IMAGE_PIXELS.toLocaleString('en-US')}`,
          })
        }
      }
    }
  }

  if (mask) {
    const maskLabel = mask.name ? `蒙版（${mask.name}）` : '蒙版图片'
    if (!Number.isFinite(mask.size) || mask.size <= 0) {
      errors.push({
        field: 'mask',
        code: 'empty_mask',
        message: `${maskLabel} 文件为空`,
      })
    } else {
      totalImageBytes += Math.trunc(mask.size)
      if (mask.size > DIAGNOSTIC_MAX_SINGLE_IMAGE_BYTES) {
        errors.push({
          field: 'mask',
          code: 'mask_too_large',
          message: `${maskLabel} 体积（${formatMiB(mask.size)}）超过单文件上限 10 MiB`,
        })
      }
    }

    if (!isAllowedDiagnosticImageMime(mask.type)) {
      errors.push({
        field: 'mask',
        code: 'unsupported_mask_mime',
        message: `${maskLabel} 格式不受支持，仅允许 PNG、JPEG、GIF 或 WebP`,
      })
    }

    const maskDecodedOk =
      !mask.decodeError &&
      isPositiveInteger(mask.width) &&
      isPositiveInteger(mask.height)

    if (!maskDecodedOk) {
      errors.push({
        field: 'mask',
        code: 'undecodable_mask',
        message: mask.decodeError
          ? `${maskLabel} 无法解码为有效图片：${mask.decodeError}`
          : `${maskLabel} 必须为可解码的受支持图片且能读取像素宽高`,
      })
    } else {
      const maskWidth = mask.width as number
      const maskHeight = mask.height as number

      if (
        maskWidth > DIAGNOSTIC_MAX_IMAGE_DIMENSION ||
        maskHeight > DIAGNOSTIC_MAX_IMAGE_DIMENSION
      ) {
        errors.push({
          field: 'mask',
          code: 'mask_dimension_exceeded',
          message: `${maskLabel} 尺寸（${maskWidth}×${maskHeight}）超过单边上限 ${DIAGNOSTIC_MAX_IMAGE_DIMENSION} px`,
        })
      }

      const maskPixels = maskWidth * maskHeight
      if (maskPixels > DIAGNOSTIC_MAX_IMAGE_PIXELS) {
        errors.push({
          field: 'mask',
          code: 'mask_pixels_exceeded',
          message: `${maskLabel} 总像素（${maskPixels.toLocaleString('en-US')}）超过上限 ${DIAGNOSTIC_MAX_IMAGE_PIXELS.toLocaleString('en-US')}`,
        })
      }

      // 首张参考图存在时，必须可解码且与蒙版宽高严格一致（首图变更或排序变化后均重新校验）
      const primaryImage = images[0]
      if (primaryImage) {
        const primaryDecodedOk =
          !primaryImage.decodeError &&
          isPositiveInteger(primaryImage.width) &&
          isPositiveInteger(primaryImage.height)
        if (!primaryDecodedOk) {
          errors.push({
            field: 'mask',
            code: 'primary_image_undecodable',
            message: '使用蒙版时，首张参考图必须可解码并具备有效像素宽高',
          })
        } else if (
          primaryImage.width !== maskWidth ||
          primaryImage.height !== maskHeight
        ) {
          errors.push({
            field: 'mask',
            code: 'mask_dimension_mismatch',
            message: `蒙版尺寸（${maskWidth}×${maskHeight}）必须与首张参考图尺寸（${primaryImage.width}×${primaryImage.height}）完全一致`,
          })
        }
      }
    }
  }

  if (totalImageBytes > DIAGNOSTIC_MAX_TOTAL_IMAGE_BYTES) {
    errors.push({
      field: 'images',
      code: 'total_images_too_large',
      message: `参考图与蒙版总体积（${formatMiB(totalImageBytes)}）超过上限 25 MiB`,
    })
  }

  const estimatedMultipartBytes = estimateDiagnosticMultipartBodyBytes({
    images,
    mask,
    extraFieldBytes: input.extraFieldBytes,
  })
  if (estimatedMultipartBytes > DIAGNOSTIC_MAX_MULTIPART_BODY_BYTES) {
    errors.push({
      field: 'images',
      code: 'multipart_body_too_large',
      message: `估算请求体总大小（${formatMiB(estimatedMultipartBytes)}）超过上限 36 MiB`,
    })
  }

  return {
    valid: errors.length === 0,
    errors,
    totalImageBytes,
    estimatedMultipartBytes,
  }
}

/**
 * 综合校验管理员单图诊断提交参数（渠道、模型、模式、额度确认、提示词、可选尺寸/画质/返回格式及编辑文件）。
 * 任一前置校验失败时前端绝不发出网络请求。
 */
export function validateDiagnosticSubmission(
  input: ValidateDiagnosticSubmissionInput,
): DiagnosticSubmissionValidationResult {
  const errors: DiagnosticValidationIssue[] = []

  const normalizedChannel = String(input.channelId ?? '').trim().toLowerCase()
  const normalizedModel = String(input.model ?? '').trim()
  const normalizedOperation = String(input.operation ?? '').trim().toLowerCase()

  if (!normalizedChannel || !CANONICAL_CHANNEL_SET.has(normalizedChannel)) {
    errors.push({
      field: 'channelId',
      code: 'invalid_channel',
      message: '请选择有效的诊断渠道（chatgpt、vivify 或 igly）',
    })
  } else if (input.channelEnabled === false) {
    errors.push({
      field: 'channelId',
      code: 'channel_disabled',
      message: `渠道 ${normalizedChannel} 当前已禁用，无法发起单图诊断`,
    })
  }

  if (!normalizedModel) {
    errors.push({
      field: 'model',
      code: 'model_required',
      message: '请选择有效的目标图片模型',
    })
  }

  if (normalizedOperation !== 'generate' && normalizedOperation !== 'edit') {
    errors.push({
      field: 'operation',
      code: 'unsupported_operation',
      message: '诊断模式仅支持文生图（generate）或参考图编辑（edit）',
    })
  }

  if (input.confirmQuotaConsumption !== true) {
    errors.push({
      field: 'confirmQuotaConsumption',
      code: 'quota_confirmation_required',
      message: '管理员单图诊断可能消耗真实上游额度，必须显式勾选确认后才能提交',
    })
  }

  if (input.n !== undefined && input.n !== 1) {
    errors.push({
      field: 'n',
      code: 'invalid_n',
      message: '管理员单图诊断固定仅允许生成 1 张图片（n=1）',
    })
  }

  const trimmedSize = String(input.size ?? '').trim()
  if (trimmedSize && getUtf8ByteLength(trimmedSize) > DIAGNOSTIC_MAX_OPTION_STRING_BYTES) {
    errors.push({
      field: 'size',
      code: 'size_too_long',
      message: `size 参数长度超过上限 ${DIAGNOSTIC_MAX_OPTION_STRING_BYTES} 字节`,
    })
  }

  const trimmedQuality = String(input.quality ?? '').trim()
  if (
    trimmedQuality &&
    getUtf8ByteLength(trimmedQuality) > DIAGNOSTIC_MAX_OPTION_STRING_BYTES
  ) {
    errors.push({
      field: 'quality',
      code: 'quality_too_long',
      message: `quality 参数长度超过上限 ${DIAGNOSTIC_MAX_OPTION_STRING_BYTES} 字节`,
    })
  }

  const normalizedFormat = String(input.responseFormat ?? '')
    .trim()
    .toLowerCase()
  if (
    normalizedFormat &&
    normalizedFormat !== 'b64_json' &&
    normalizedFormat !== 'url'
  ) {
    errors.push({
      field: 'responseFormat',
      code: 'invalid_response_format',
      message: 'response_format 仅支持 b64_json 或 url',
    })
  }

  const promptRes = validateDiagnosticPrompt(input.prompt)
  if (!promptRes.valid && promptRes.issue) {
    errors.push(promptRes.issue)
  }

  const images = input.images ?? []
  const mask = input.mask ?? null

  let totalImageBytes = 0
  let estimatedMultipartBytes = 0

  if (normalizedOperation === 'edit') {
    const channelSupportsEdit =
      input.channelSupportsEdit !== undefined
        ? input.channelSupportsEdit &&
          isDiagnosticChannelEditSupported(normalizedChannel)
        : isDiagnosticChannelEditSupported(normalizedChannel)

    if (
      CANONICAL_CHANNEL_SET.has(normalizedChannel) &&
      !channelSupportsEdit
    ) {
      errors.push({
        field: 'operation',
        code: 'edit_not_supported_for_channel',
        message: `渠道 ${normalizedChannel} 仅支持文生图（generate），不支持参考图编辑（edit）`,
      })
    }

    const extraFieldBytes =
      promptRes.byteLength +
      getUtf8ByteLength(normalizedChannel) +
      getUtf8ByteLength(normalizedModel) +
      getUtf8ByteLength(trimmedSize) +
      getUtf8ByteLength(trimmedQuality) +
      getUtf8ByteLength(normalizedFormat)

    const filesRes = validateDiagnosticEditFiles({
      images,
      mask,
      extraFieldBytes,
    })
    totalImageBytes = filesRes.totalImageBytes
    estimatedMultipartBytes = filesRes.estimatedMultipartBytes
    if (!filesRes.valid) {
      errors.push(...filesRes.errors)
    }
  } else if (normalizedOperation === 'generate') {
    if (images.length > 0 || mask !== null) {
      errors.push({
        field: 'images',
        code: 'generate_disallows_files',
        message: '文生图模式不接受参考图或蒙版，请移除附件或切换至编辑模式',
      })
    }
  }

  return {
    valid: errors.length === 0,
    errors,
    promptByteLength: promptRes.byteLength,
    totalImageBytes,
    estimatedMultipartBytes,
  }
}

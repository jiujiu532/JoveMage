import { describe, expect, it } from 'vitest'
import {
  DIAGNOSTIC_MAX_EDIT_IMAGES,
  DIAGNOSTIC_MAX_IMAGE_DIMENSION,
  DIAGNOSTIC_MAX_IMAGE_PIXELS,
  DIAGNOSTIC_MAX_MULTIPART_BODY_BYTES,
  DIAGNOSTIC_MAX_PROMPT_UTF8_BYTES,
  DIAGNOSTIC_MAX_SINGLE_IMAGE_BYTES,
  DIAGNOSTIC_MAX_TOTAL_IMAGE_BYTES,
  getUtf8ByteLength,
  isAllowedDiagnosticImageMime,
  isDiagnosticChannelEditSupported,
  validateDiagnosticEditFiles,
  validateDiagnosticPrompt,
  validateDiagnosticSubmission,
  type DiagnosticImageCandidate,
} from './diagnosticValidation'

function makeValidImage(
  overrides?: Partial<DiagnosticImageCandidate>,
): DiagnosticImageCandidate {
  return {
    name: 'ref.png',
    size: 512 * 1024,
    type: 'image/png',
    width: 1024,
    height: 1024,
    ...overrides,
  }
}

describe('diagnosticValidation 单图诊断前置输入校验', () => {
  it('getUtf8ByteLength 与 validateDiagnosticPrompt 精确校验 UTF-8 字节上限（32 KiB）', () => {
    expect(getUtf8ByteLength('')).toBe(0)
    expect(getUtf8ByteLength('abc')).toBe(3)
    expect(getUtf8ByteLength('中文')).toBe(6)
    expect(getUtf8ByteLength('😀')).toBe(4)

    expect(validateDiagnosticPrompt('')).toMatchObject({
      valid: false,
      issue: { code: 'prompt_required' },
    })
    expect(validateDiagnosticPrompt('   \n\t  ')).toMatchObject({
      valid: false,
      issue: { code: 'prompt_required' },
    })

    // 精确边界：32768 字节通过，32769 字节拒绝
    const exactAscii = 'a'.repeat(DIAGNOSTIC_MAX_PROMPT_UTF8_BYTES)
    expect(validateDiagnosticPrompt(exactAscii)).toEqual({
      valid: true,
      trimmedPrompt: exactAscii,
      byteLength: DIAGNOSTIC_MAX_PROMPT_UTF8_BYTES,
    })

    const overflowAscii = 'a'.repeat(DIAGNOSTIC_MAX_PROMPT_UTF8_BYTES + 1)
    expect(validateDiagnosticPrompt(overflowAscii)).toMatchObject({
      valid: false,
      issue: { code: 'prompt_too_long' },
    })

    // 多字节 UTF-8：10922 个汉字 = 32766 字节通过；10923 个汉字 = 32769 字节拒绝
    expect(validateDiagnosticPrompt('图'.repeat(10_922)).valid).toBe(true)
    expect(validateDiagnosticPrompt('图'.repeat(10_923))).toMatchObject({
      valid: false,
      issue: { code: 'prompt_too_long' },
    })
  })

  it('validateDiagnosticEditFiles 严格校验张数、MIME、体积、像素与首图蒙版尺寸匹配', () => {
    // 允许的 4 种 MIME 与拒绝的格式
    for (const okMime of [
      'image/png',
      'image/jpeg',
      'image/gif',
      'image/webp',
    ]) {
      expect(isAllowedDiagnosticImageMime(okMime)).toBe(true)
    }
    for (const badMime of [
      'image/svg+xml',
      'image/bmp',
      'image/avif',
      'application/pdf',
      'text/plain',
      '',
    ]) {
      expect(isAllowedDiagnosticImageMime(badMime)).toBe(false)
    }

    // 0 张拒绝，16 张边界通过，17 张拒绝
    expect(validateDiagnosticEditFiles({ images: [] })).toMatchObject({
      valid: false,
      errors: [expect.objectContaining({ code: 'missing_image' })],
    })

    const sixteen = Array.from({ length: DIAGNOSTIC_MAX_EDIT_IMAGES }, (_, i) =>
      makeValidImage({ name: `ref-${i}.png`, size: 1024 * 1024 }),
    )
    expect(validateDiagnosticEditFiles({ images: sixteen }).valid).toBe(true)

    const seventeen = [...sixteen, makeValidImage({ name: 'extra.png', size: 1024 })]
    expect(
      validateDiagnosticEditFiles({ images: seventeen }).errors.some(
        (e) => e.code === 'too_many_images',
      ),
    ).toBe(true)

    // 单文件 10 MiB 边界
    expect(
      validateDiagnosticEditFiles({
        images: [makeValidImage({ size: DIAGNOSTIC_MAX_SINGLE_IMAGE_BYTES })],
      }).valid,
    ).toBe(true)
    expect(
      validateDiagnosticEditFiles({
        images: [
          makeValidImage({ size: DIAGNOSTIC_MAX_SINGLE_IMAGE_BYTES + 1 }),
        ],
      }).errors.some((e) => e.code === 'single_image_too_large'),
    ).toBe(true)

    // 参考图 + 蒙版合计 25 MiB 边界
    expect(
      validateDiagnosticEditFiles({
        images: [
          makeValidImage({ size: 10 * 1024 * 1024 }),
          makeValidImage({ size: 10 * 1024 * 1024 }),
        ],
        mask: makeValidImage({ name: 'mask.png', size: 5 * 1024 * 1024 }),
      }).valid,
    ).toBe(true)

    expect(
      validateDiagnosticEditFiles({
        images: [
          makeValidImage({ size: 10 * 1024 * 1024 }),
          makeValidImage({ size: 10 * 1024 * 1024 }),
        ],
        mask: makeValidImage({
          name: 'mask.png',
          size: 5 * 1024 * 1024 + 1,
        }),
      }).errors.some((e) => e.code === 'total_images_too_large'),
    ).toBe(true)

    // multipart 总请求体 36 MiB 上限
    const hugeMultipart = validateDiagnosticEditFiles({
      images: [makeValidImage({ size: 10 * 1024 * 1024 })],
      extraFieldBytes: DIAGNOSTIC_MAX_MULTIPART_BODY_BYTES,
    })
    expect(
      hugeMultipart.errors.some((e) => e.code === 'multipart_body_too_large'),
    ).toBe(true)

    // 单边 8192 与总像素 36,000,000 边界
    expect(
      validateDiagnosticEditFiles({
        images: [
          makeValidImage({
            width: DIAGNOSTIC_MAX_IMAGE_DIMENSION,
            height: 4000,
          }),
        ],
      }).valid,
    ).toBe(true)
    expect(
      validateDiagnosticEditFiles({
        images: [
          makeValidImage({
            width: DIAGNOSTIC_MAX_IMAGE_DIMENSION + 1,
            height: 100,
          }),
        ],
      }).errors.some((e) => e.code === 'dimension_exceeded'),
    ).toBe(true)
    expect(
      validateDiagnosticEditFiles({
        images: [makeValidImage({ width: 6000, height: 6000 })],
      }).valid,
    ).toBe(true)
    expect(6001 * 6000).toBeGreaterThan(DIAGNOSTIC_MAX_IMAGE_PIXELS)
    expect(
      validateDiagnosticEditFiles({
        images: [makeValidImage({ width: 6001, height: 6000 })],
      }).errors.some((e) => e.code === 'pixels_exceeded'),
    ).toBe(true)

    // 蒙版必须可解码且与首张参考图尺寸严格一致；更换或重排首图后失配必须拦截
    const imgA = makeValidImage({ name: 'a.png', width: 1024, height: 768 })
    const imgB = makeValidImage({ name: 'b.png', width: 512, height: 512 })
    const maskForA = makeValidImage({
      name: 'mask.png',
      width: 1024,
      height: 768,
    })

    // [imgA, imgB] + maskForA -> 首图匹配，通过
    expect(
      validateDiagnosticEditFiles({
        images: [imgA, imgB],
        mask: maskForA,
      }).valid,
    ).toBe(true)

    // 调整排序为 [imgB, imgA] 后，首图变为 512x512 -> 蒙版失配被拦截
    expect(
      validateDiagnosticEditFiles({
        images: [imgB, imgA],
        mask: maskForA,
      }).errors.some((e) => e.code === 'mask_dimension_mismatch'),
    ).toBe(true)

    // 不可解码蒙版被拦截
    expect(
      validateDiagnosticEditFiles({
        images: [imgA],
        mask: makeValidImage({
          name: 'bad-mask.png',
          width: null,
          height: null,
          decodeError: 'corrupt png',
        }),
      }).errors.some((e) => e.code === 'undecodable_mask'),
    ).toBe(true)

    // 确认总字节边界常量对齐 Go 默认值
    expect(DIAGNOSTIC_MAX_TOTAL_IMAGE_BYTES).toBe(25 * 1024 * 1024)
  })

  it('validateDiagnosticSubmission 拦截未确认耗额、不支持编辑渠道与非法参数', () => {
    expect(isDiagnosticChannelEditSupported('chatgpt')).toBe(true)
    expect(isDiagnosticChannelEditSupported('vivify')).toBe(false)
    expect(isDiagnosticChannelEditSupported('igly')).toBe(false)

    // 正常文生图提交通过
    expect(
      validateDiagnosticSubmission({
        channelId: 'vivify',
        model: 'vivify-flux-2',
        operation: 'generate',
        prompt: 'a serene mountain lake at dawn',
        confirmQuotaConsumption: true,
        n: 1,
        responseFormat: 'b64_json',
      }).valid,
    ).toBe(true)

    // 未确认耗额直接拦截
    const unconfirmed = validateDiagnosticSubmission({
      channelId: 'chatgpt',
      model: 'gpt-image-2.6',
      operation: 'generate',
      prompt: 'test',
      confirmQuotaConsumption: false,
    })
    expect(unconfirmed.valid).toBe(false)
    expect(
      unconfirmed.errors.some((e) => e.code === 'quota_confirmation_required'),
    ).toBe(true)

    // Vivify 与 igly 的 edit 均明确拦截并说明原因
    for (const unsupportedChannel of ['vivify', 'igly'] as const) {
      const res = validateDiagnosticSubmission({
        channelId: unsupportedChannel,
        model: `${unsupportedChannel}-model`,
        operation: 'edit',
        prompt: 'edit test',
        confirmQuotaConsumption: true,
        images: [makeValidImage()],
      })
      expect(res.valid).toBe(false)
      const editErr = res.errors.find(
        (e) => e.code === 'edit_not_supported_for_channel',
      )
      expect(editErr).toBeDefined()
      expect(editErr?.message).toContain(unsupportedChannel)
    }

    // ChatGPT 多参考图 + 首图蒙版编辑通过
    expect(
      validateDiagnosticSubmission({
        channelId: 'chatgpt',
        model: 'gpt-image-2.6',
        operation: 'edit',
        prompt: 'replace sky with aurora',
        confirmQuotaConsumption: true,
        n: 1,
        size: '1024x1024',
        quality: 'high',
        responseFormat: 'url',
        images: [
          makeValidImage({ name: 'first.png', width: 1024, height: 1024 }),
          makeValidImage({ name: 'second.webp', type: 'image/webp', width: 800, height: 600 }),
        ],
        mask: makeValidImage({ name: 'mask.png', width: 1024, height: 1024 }),
      }).valid,
    ).toBe(true)

    // generate 夹带参考图或蒙版、n!=1、禁用渠道与非法 responseFormat 均被拦截
    const badGenerate = validateDiagnosticSubmission({
      channelId: 'chatgpt',
      channelEnabled: false,
      model: 'gpt-image-2.6',
      operation: 'generate',
      prompt: 'test',
      confirmQuotaConsumption: true,
      n: 2,
      responseFormat: 'raw',
      images: [makeValidImage()],
    })
    expect(badGenerate.valid).toBe(false)
    expect(badGenerate.errors.map((e) => e.code)).toEqual(
      expect.arrayContaining([
        'channel_disabled',
        'invalid_n',
        'invalid_response_format',
        'generate_disallows_files',
      ]),
    )
  })
})

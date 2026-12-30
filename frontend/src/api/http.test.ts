import { afterEach, describe, expect, it, vi } from 'vitest'
import { ConsoleServiceError } from '@/contracts/console'
import {
  createAdminHttpClient,
  DEFAULT_WRITE_TIMEOUT_MS,
  DIAGNOSTIC_IMAGE_TIMEOUT_MS,
  STORAGE_LONG_OP_TIMEOUT_MS,
  toConsoleErrorInfo,
} from './http'
import { parseApiErrorEnvelope } from './schemas'

function jsonResponse(
  body: unknown,
  init?: { status?: number; headers?: Record<string, string> },
): Response {
  const status = init?.status ?? 200
  const headers = new Headers({
    'Content-Type': 'application/json',
    ...(init?.headers ?? {}),
  })
  return new Response(body === undefined ? '' : JSON.stringify(body), {
    status,
    headers,
  })
}

afterEach(() => {
  vi.useRealTimers()
})

describe('http.ts FormData 通道、操作级超时常量与安全请求头', () => {
  it('导出约定的默认与长操作超时常量', () => {
    expect(DEFAULT_WRITE_TIMEOUT_MS).toBe(45_000)
    expect(DIAGNOSTIC_IMAGE_TIMEOUT_MS).toBe(1_200_000)
    expect(STORAGE_LONG_OP_TIMEOUT_MS).toBe(120_000)
  })

  it('FormData 写请求不设置 Content-Type（由浏览器自动生成 boundary），保留 CSRF、same-origin、no-store 与可选 Idempotency-Key', async () => {
    const fetchMock = vi.fn<typeof fetch>(async () => jsonResponse({ ok: true }))
    const client = createAdminHttpClient({
      apiBase: '/jovemage',
      fetchImpl: fetchMock,
    })

    const form = new FormData()
    form.append('channel_id', 'chatgpt')
    form.append('operation', 'edit')
    form.append(
      'image',
      new File([new Uint8Array([1, 2, 3])], 'first.png', { type: 'image/png' }),
    )
    form.append(
      'image',
      new File([new Uint8Array([4, 5, 6])], 'second.png', { type: 'image/png' }),
    )

    await client.post('/api/diagnostics/images', {
      body: form,
      csrfToken: 'csrf-multipart-123',
      idempotencyKey: 'diag-idem-001',
      timeoutMs: DIAGNOSTIC_IMAGE_TIMEOUT_MS,
    })

    expect(fetchMock).toHaveBeenCalledTimes(1)
    const [url, init] = fetchMock.mock.calls[0]!
    expect(url).toBe('/jovemage/api/diagnostics/images')
    expect(init?.method).toBe('POST')
    expect(init?.credentials).toBe('same-origin')
    expect(init?.cache).toBe('no-store')
    expect(init?.body).toBe(form)

    const headers = new Headers(init?.headers)
    expect(headers.get('Content-Type')).toBeNull()
    expect(headers.get('Accept')).toBe('application/json')
    expect(headers.get('X-CSRF-Token')).toBe('csrf-multipart-123')
    expect(headers.get('Idempotency-Key')).toBe('diag-idem-001')
    expect(headers.get('Origin')).toBeNull()
    expect(headers.get('Authorization')).toBeNull()
  })

  it('普通 JSON 写请求继续设置 application/json 并序列化，忽略含控制字符的 Idempotency-Key', async () => {
    const fetchMock = vi.fn<typeof fetch>(async () => jsonResponse({ ok: true }))
    const client = createAdminHttpClient({
      apiBase: '',
      fetchImpl: fetchMock,
    })

    await client.post('/api/logs/delete', {
      body: { ids: ['log-1'] },
      csrfToken: 'csrf-json-456',
      idempotencyKey: 'bad\r\ninjected: 1',
    })

    const [, init] = fetchMock.mock.calls[0]!
    const headers = new Headers(init?.headers)
    expect(headers.get('Content-Type')).toBe('application/json')
    expect(headers.get('X-CSRF-Token')).toBe('csrf-json-456')
    expect(headers.get('Idempotency-Key')).toBeNull()
    expect(init?.body).toBe(JSON.stringify({ ids: ['log-1'] }))
  })

  it('支持单次操作级长超时覆盖默认写超时（如 120s 与 1200s），超时后标记 outcomeUnknown=true', async () => {
    vi.useFakeTimers()
    const fetchMock = vi.fn<typeof fetch>(
      (_input, init) =>
        new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener(
            'abort',
            () => reject(new DOMException('aborted', 'AbortError')),
            { once: true },
          )
        }),
    )

    const client = createAdminHttpClient({
      apiBase: '',
      fetchImpl: fetchMock,
    })

    const pending = client.post('/api/images/reconcile', {
      body: { verify_remote: true },
      csrfToken: 'csrf-1',
      timeoutMs: STORAGE_LONG_OP_TIMEOUT_MS,
    })

    let settled = false
    void pending.then(
      () => {
        settled = true
      },
      () => {
        settled = true
      },
    )

    // 超过默认 45s 写超时仍不应中断
    await vi.advanceTimersByTimeAsync(DEFAULT_WRITE_TIMEOUT_MS + 5_000)
    expect(settled).toBe(false)

    // 到达 120s 才触发超时并标记 outcomeUnknown=true
    const caughtPromise = pending.catch((err: unknown) => err)
    await vi.advanceTimersByTimeAsync(STORAGE_LONG_OP_TIMEOUT_MS)
    const err = await caughtPromise
    expect(err).toBeInstanceOf(ConsoleServiceError)
    expect((err as ConsoleServiceError).code).toBe('request_timeout')
    expect((err as ConsoleServiceError).outcomeUnknown).toBe(true)
  })
})

describe('parseApiErrorEnvelope 与 http.ts 错误信封（errorType / elapsedMs / 限流分流 / F4 错误码）', () => {
  it('区分登录限流与 /api/* 接口限流，并保持无 path 调用向后兼容', () => {
    // 1. /auth/login 429 -> 登录限流文案
    const auth429 = parseApiErrorEnvelope(
      429,
      { detail: { code: 'rate_limited', error: 'raw-ip-10.0.0.1' } },
      '30',
      { path: '/auth/login' },
    )
    expect(auth429.kind).toBe('rate_limited')
    expect(auth429.retryAfterSeconds).toBe(30)
    expect(auth429.message).toBe('登录尝试过于频繁，请在 30 秒后重试')
    expect(auth429.message).not.toContain('10.0.0.1')

    // 2. /api/diagnostics/images 429 带秒数 -> 普通/上游限流文案（绝不误报登录限流）
    const api429WithSecs = parseApiErrorEnvelope(
      429,
      {
        detail: {
          code: 'rate_limit_exceeded',
          type: 'rate_limit_error',
          elapsed_ms: 1420,
          retry_after_secs: 18,
          error: 'upstream Bearer secret-token-999 throttled',
        },
      },
      null,
      { path: '/api/diagnostics/images' },
    )
    expect(api429WithSecs.kind).toBe('rate_limited')
    expect(api429WithSecs.code).toBe('rate_limit_exceeded')
    expect(api429WithSecs.errorType).toBe('rate_limit_error')
    expect(api429WithSecs.elapsedMs).toBe(1420)
    expect(api429WithSecs.retryAfterSeconds).toBe(18)
    expect(api429WithSecs.message).toBe('请求触发限流，请在 18 秒后重试')
    expect(api429WithSecs.message).not.toContain('登录')
    expect(api429WithSecs.message).not.toContain('secret-token-999')

    // 3. /api/* 429 无秒数 -> 通用限流冷却文案
    const api429NoSecs = parseApiErrorEnvelope(
      429,
      { detail: { code: 'rate_limited', error: 'too fast' } },
      null,
      { path: '/api/diagnostics/images' },
    )
    expect(api429NoSecs.message).toBe('请求触发限流，请冷却结束后再试')

    // 4. 无 path 且 code=rate_limited -> 向后兼容既有登录限流断言
    const legacy429 = parseApiErrorEnvelope(
      429,
      { detail: { code: 'rate_limited', error: 'login limit' } },
      '45',
    )
    expect(legacy429.message).toBe('登录尝试过于频繁，请在 45 秒后重试')
  })

  it('校验白名单 errorType 与非负 elapsedMs，过滤非法 type 且不透传原始 detail.error', () => {
    const valid = parseApiErrorEnvelope(
      400,
      {
        detail: {
          code: 'quota_confirmation_required',
          type: 'invalid_request_error',
          elapsed_ms: 0,
          error: 'RAW SECRET ERROR SHOULD NOT LEAK',
        },
      },
      null,
      { path: '/api/diagnostics/images' },
    )
    expect(valid.code).toBe('quota_confirmation_required')
    expect(valid.errorType).toBe('invalid_request_error')
    expect(valid.elapsedMs).toBe(0)
    expect(valid.kind).toBe('validation')
    expect(valid.message).not.toContain('RAW SECRET')

    const badType = parseApiErrorEnvelope(
      500,
      {
        detail: {
          code: 'upstream_error',
          type: 'INVALID SPACE OR SECRET: Bearer abc',
          elapsed_ms: -5,
          error: 'raw panic stack',
        },
      },
      null,
      { path: '/api/diagnostics/images' },
    )
    expect(badType.code).toBe('upstream_error')
    expect(badType.errorType).toBeNull()
    expect(badType.elapsedMs).toBeNull()
    expect(badType.message).not.toContain('raw panic')

    // 可选附加字段为 null 或单一字段畸形时，绝不可整对象失败而吞掉稳定 code 与其他合法字段
    const withNullOptionals = parseApiErrorEnvelope(
      504,
      {
        detail: {
          code: 'verification_pending',
          type: 'server_error',
          elapsed_ms: null,
          retry_after_secs: null,
          error: null,
        },
      },
      null,
      { path: '/api/diagnostics/images' },
    )
    expect(withNullOptionals.code).toBe('verification_pending')
    expect(withNullOptionals.kind).toBe('conflict')
    expect(withNullOptionals.errorType).toBe('server_error')
    expect(withNullOptionals.elapsedMs).toBeNull()
    expect(withNullOptionals.retryAfterSeconds).toBeNull()

    const withMalformedSibling = parseApiErrorEnvelope(
      409,
      {
        detail: {
          code: 'generation_conflict',
          elapsed_ms: 'not-a-number',
          retry_after_secs: -10,
          type: 12345,
          error: { unexpected: 'object' },
          current_generation: 9,
        },
      },
      null,
      { path: '/api/logs/delete' },
    )
    expect(withMalformedSibling.code).toBe('generation_conflict')
    expect(withMalformedSibling.kind).toBe('conflict')
    expect(withMalformedSibling.errorType).toBeNull()
    expect(withMalformedSibling.elapsedMs).toBeNull()
    expect(withMalformedSibling.retryAfterSeconds).toBeNull()
    expect(withMalformedSibling.conflictGeneration).toBe(9)
  })

  it('覆盖全部 F4 真实 Go 错误码映射并在 http.ts 透传 errorType、elapsedMs 与 502/504 outcomeUnknown', async () => {
    const expectedCodes = [
      ['quota_confirmation_required', 400, 'validation'],
      ['verification_pending', 409, 'conflict'],
      ['stale_resolution_token', 409, 'conflict'],
      ['resolution_token_invalid', 409, 'conflict'],
      ['resolution_token_expired', 409, 'conflict'],
      ['task_state_conflict', 409, 'conflict'],
      ['resolution_conflict', 409, 'conflict'],
      ['stale_write', 409, 'conflict'],
      ['stale_gallery_tags', 409, 'conflict'],
      ['invalid_task_id', 400, 'validation'],
      ['edit_not_supported', 400, 'validation'],
      ['unsupported_operation', 400, 'validation'],
      ['unknown_model', 400, 'validation'],
      ['channel_disabled', 400, 'validation'],
      ['no_available_account', 503, 'unavailable'],
      ['no_available_accounts', 503, 'unavailable'],
      ['node_not_configured', 400, 'validation'],
      ['storage_node_not_found', 400, 'validation'],
      ['node_disabled', 400, 'validation'],
      ['storage_node_disabled', 400, 'validation'],
      ['media_sync_not_ready', 503, 'unavailable'],
      ['storage_sync_unavailable', 503, 'unavailable'],
      ['storage_paused', 503, 'maintenance'],
      ['request_too_large', 413, 'validation'],
      ['payload_too_large', 413, 'validation'],
      ['invalid_image', 400, 'validation'],
      ['mask_dimension_mismatch', 400, 'validation'],
      ['logs_delete_failed', 500, 'server_error'],
      ['gallery_write_failed', 500, 'server_error'],
      ['tags_write_failed', 500, 'server_error'],
      ['image_not_found', 404, 'validation'],
      ['image_tasks_read_failed', 503, 'unavailable'],
      ['gallery_read_failed', 503, 'unavailable'],
      ['images_read_failed', 503, 'unavailable'],
      ['pending_verifications_read_failed', 503, 'unavailable'],
    ] as const

    for (const [code, status, kind] of expectedCodes) {
      const parsed = parseApiErrorEnvelope(
        status,
        { detail: { code, error: `raw-${code}-secret` } },
        null,
        { path: '/api/diagnostics/images' },
      )
      expect(parsed.code).toBe(code)
      expect(parsed.kind).toBe(kind)
      expect(parsed.message).not.toContain(`raw-${code}-secret`)
    }

    // 经 http.ts 发出的 504 verification_pending 写响应同时保留 code / errorType / elapsedMs 且标记 outcomeUnknown=true
    const fetchMock = vi.fn<typeof fetch>(async () =>
      jsonResponse(
        {
          detail: {
            code: 'verification_pending',
            type: 'server_error',
            elapsed_ms: 15890,
            error: 'internal upstream host 10.2.3.4 disconnected',
          },
        },
        { status: 504 },
      ),
    )

    const client = createAdminHttpClient({ apiBase: '', fetchImpl: fetchMock })

    let caught: unknown
    try {
      await client.post('/api/diagnostics/images', {
        body: { confirm_quota_consumption: true },
        csrfToken: 'csrf-diag',
      })
    } catch (err) {
      caught = err
    }

    expect(caught).toBeInstanceOf(ConsoleServiceError)
    const ce = caught as ConsoleServiceError
    expect(ce.status).toBe(504)
    expect(ce.code).toBe('verification_pending')
    expect(ce.errorType).toBe('server_error')
    expect(ce.elapsedMs).toBe(15890)
    expect(ce.outcomeUnknown).toBe(true)
    expect(ce.message).not.toContain('10.2.3.4')

    const info = toConsoleErrorInfo(ce)
    expect(info.errorType).toBe('server_error')
    expect(info.elapsedMs).toBe(15890)
    expect(info.outcomeUnknown).toBe(true)
  })
})

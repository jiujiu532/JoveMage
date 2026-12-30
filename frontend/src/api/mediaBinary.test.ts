import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ConsoleServiceError } from '@/contracts/console'
import { isAbortError } from './http'
import {
  createPrivateMediaClient,
  DEFAULT_THUMBNAIL_CONCURRENCY,
  getActivePrivateMediaUrlCount,
  isAllowedRasterMimeType,
  revokeAllActivePrivateMediaUrls,
} from './mediaBinary'

const SAMPLE_PNG_BYTES = new Uint8Array([
  0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
  0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
])

function imageResponse(
  contentType = 'image/png',
  bytes: Uint8Array = SAMPLE_PNG_BYTES,
  status = 200,
): Response {
  const headers = new Headers()
  if (contentType) {
    headers.set('Content-Type', contentType)
  }
  const copy = new Uint8Array(bytes.byteLength)
  copy.set(bytes)
  return new Response(copy, { status, headers })
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

describe('mediaBinary 受控同源私有媒体二进制读取与有界并发队列', () => {
  let urlSeq = 0
  let createdUrls: string[] = []
  let revokedUrls: string[] = []
  const origCreateObjectURL = URL.createObjectURL
  const origRevokeObjectURL = URL.revokeObjectURL

  beforeEach(() => {
    revokeAllActivePrivateMediaUrls()
    urlSeq = 0
    createdUrls = []
    revokedUrls = []
    URL.createObjectURL = vi.fn(() => {
      urlSeq += 1
      const url = `blob:http://localhost/private-media-${urlSeq}`
      createdUrls.push(url)
      return url
    })
    URL.revokeObjectURL = vi.fn((url: string) => {
      revokedUrls.push(url)
    })
  })

  afterEach(() => {
    revokeAllActivePrivateMediaUrls()
    URL.createObjectURL = origCreateObjectURL
    URL.revokeObjectURL = origRevokeObjectURL
  })

  it('发请求前强制校验同源私图路径，拒绝越源、协议相对、userinfo、穿越、凭据查询与非光栅扩展名（零请求）', async () => {
    const fetchMock = vi.fn<typeof fetch>()
    const client = createPrivateMediaClient({
      apiBase: '/jovemage',
      currentOrigin: 'https://console.example.test',
      fetchImpl: fetchMock,
    })

    const badUrls = [
      'https://evil.example.test/images/2026/a.png',
      '//evil.example.test/images/2026/a.png',
      'https://user:pass@console.example.test/images/2026/a.png',
      '/images/../secret.png',
      '/images/2026/%2e%2e/secret.png',
      '/images/2026/a%2fb.png',
      '/images/2026/vector.svg',
      '/images/2026/page.html',
      '/images/2026/a.png?token=leak-123',
      '/images/2026/a.png?resolution_token=rt-leak',
      'javascript:alert(1)',
      'file-service://file-abc',
      '/api/keys',
      '',
    ]

    for (const bad of badUrls) {
      await expect(client.fetchPrivateMediaBlob(bad)).rejects.toMatchObject({
        kind: 'validation',
        code: 'invalid_media_url',
      })
    }
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('支持根路径与反代子路径基址、fallbackLogicalPath，并强制 same-origin / no-store / redirect: manual', async () => {
    const fetchMock = vi.fn<typeof fetch>(async () =>
      imageResponse('image/webp; charset=binary'),
    )
    const client = createPrivateMediaClient({
      apiBase: '/jovemage',
      currentOrigin: 'https://console.example.test',
      fetchImpl: fetchMock,
    })

    const res = await client.fetchPrivateMediaBlob(
      '/jovemage/image-thumbnails/2026-12-29/sample.png',
    )
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const [url, init] = fetchMock.mock.calls[0]!
    expect(url).toBe('/jovemage/image-thumbnails/2026-12-29/sample.png')
    expect(init?.method).toBe('GET')
    expect(init?.credentials).toBe('same-origin')
    expect(init?.cache).toBe('no-store')
    expect(init?.redirect).toBe('manual')
    const headers = new Headers(init?.headers)
    expect(headers.get('Authorization')).toBeNull()
    expect(headers.get('Origin')).toBeNull()

    expect(res.contentType).toBe('image/webp')
    expect(res.size).toBe(SAMPLE_PNG_BYTES.byteLength)
    expect(res.objectUrl).toBe('blob:http://localhost/private-media-1')
    expect(getActivePrivateMediaUrlCount()).toBe(1)

    // revoke() 必须幂等
    res.revoke()
    res.revoke()
    expect(revokedUrls).toEqual(['blob:http://localhost/private-media-1'])
    expect(getActivePrivateMediaUrlCount()).toBe(0)

    // 主 URL 被拒时走受控 fallbackLogicalPath
    const resFallback = await client.fetchPrivateMediaBlob(
      'https://external-cdn.invalid/images/raw.png',
      { fallbackLogicalPath: '/images/2026-12-29/safe.png' },
    )
    expect(fetchMock.mock.calls[1]?.[0]).toBe(
      '/jovemage/images/2026-12-29/safe.png',
    )
    resFallback.revoke()
  })

  it('拒绝 opaqueredirect、3xx 状态码与 response.redirected=true，绝不跟随不受控重定向', async () => {
    const cases: Array<() => Response> = [
      () =>
        ({
          type: 'opaqueredirect',
          status: 0,
          ok: false,
          redirected: false,
          headers: new Headers(),
        }) as unknown as Response,
      () =>
        new Response(null, {
          status: 302,
          headers: { Location: 'https://evil.example.test/pwn.png' },
        }),
      () =>
        ({
          type: 'basic',
          status: 200,
          ok: true,
          redirected: true,
          headers: new Headers({ 'Content-Type': 'image/png' }),
          blob: async () => new Blob([SAMPLE_PNG_BYTES], { type: 'image/png' }),
        }) as unknown as Response,
    ]

    for (const makeResp of cases) {
      const client = createPrivateMediaClient({
        apiBase: '',
        fetchImpl: vi.fn<typeof fetch>(async () => makeResp()),
      })
      await expect(
        client.fetchPrivateMediaBlob('/images/2026/a.png'),
      ).rejects.toMatchObject({
        kind: 'validation',
        code: 'media_redirect_forbidden',
      })
    }
    expect(createdUrls).toHaveLength(0)
  })

  it('2xx 强制校验光栅图 MIME 白名单，显式拒绝 image/svg+xml、text/html、application/json 与空 Content-Type', async () => {
    expect(isAllowedRasterMimeType('image/png')).toBe(true)
    expect(isAllowedRasterMimeType('image/jpeg; charset=binary')).toBe(true)
    expect(isAllowedRasterMimeType('image/webp')).toBe(true)
    expect(isAllowedRasterMimeType('image/gif')).toBe(true)
    expect(isAllowedRasterMimeType('image/bmp')).toBe(true)
    expect(isAllowedRasterMimeType('image/avif')).toBe(true)

    const forbiddenTypes = [
      'image/svg+xml',
      'image/svg+xml; charset=utf-8',
      'text/html',
      'application/json',
      'application/octet-stream',
      '',
    ]

    for (const ct of forbiddenTypes) {
      expect(isAllowedRasterMimeType(ct)).toBe(false)
      const client = createPrivateMediaClient({
        apiBase: '',
        fetchImpl: vi.fn<typeof fetch>(async () => imageResponse(ct)),
      })
      await expect(
        client.fetchPrivateMediaBlob('/images/2026/sample.png'),
      ).rejects.toMatchObject({
        kind: 'server_error',
        code: 'unsupported_media_type',
      })
    }
    expect(createdUrls).toHaveLength(0)
  })

  it('2xx 返回 0 字节空图片载荷时显式报错拒绝，绝不创建 Object URL', async () => {
    const client = createPrivateMediaClient({
      apiBase: '',
      fetchImpl: vi.fn<typeof fetch>(async () =>
        imageResponse('image/png', new Uint8Array(0), 200),
      ),
    })

    await expect(
      client.fetchPrivateMediaBlob('/images/2026/empty.png'),
    ).rejects.toMatchObject({
      kind: 'server_error',
      status: 200,
      code: 'empty_media_body',
      outcomeUnknown: false,
    })
    expect(createdUrls).toHaveLength(0)
    expect(getActivePrivateMediaUrlCount()).toBe(0)
  })

  it('正确处理 401（合流 onUnauthorized）、404 与 503（含 maintenance_mode）且绝不泄露响应原文', async () => {
    const onUnauthorized = vi.fn()
    let mode: '401' | '404' | '503_maint' | '503_raw' = '401'
    const client = createPrivateMediaClient({
      apiBase: '',
      getSessionEpoch: () => 7,
      onUnauthorized,
      fetchImpl: vi.fn<typeof fetch>(async () => {
        if (mode === '401') {
          return new Response(
            JSON.stringify({ detail: { code: 'unauthorized', error: 'secret-401-body' } }),
            { status: 401, headers: { 'Content-Type': 'application/json' } },
          )
        }
        if (mode === '404') {
          return new Response('secret-fs-path:/var/data/images/a.png', {
            status: 404,
            headers: { 'Content-Type': 'text/plain' },
          })
        }
        if (mode === '503_maint') {
          return new Response(
            JSON.stringify({
              detail: { code: 'maintenance_mode', error: 'secret-restore-lock' },
            }),
            { status: 503, headers: { 'Content-Type': 'application/json' } },
          )
        }
        return new Response('webdav://admin:pass123@nas.internal/img', {
          status: 503,
          headers: { 'Content-Type': 'text/plain' },
        })
      }),
    })

    await expect(
      client.fetchPrivateMediaBlob('/images/2026/a.png'),
    ).rejects.toMatchObject({ kind: 'unauthorized', status: 401 })
    expect(onUnauthorized).toHaveBeenCalledWith(7)

    async function expectServiceError(
      promise: Promise<unknown>,
    ): Promise<ConsoleServiceError> {
      try {
        await promise
      } catch (err) {
        expect(err).toBeInstanceOf(ConsoleServiceError)
        return err as ConsoleServiceError
      }
      throw new Error('expected ConsoleServiceError to be thrown')
    }

    mode = '404'
    const err404 = await expectServiceError(
      client.fetchPrivateMediaBlob('/images/2026/a.png'),
    )
    expect(err404.status).toBe(404)
    expect(err404.message).not.toContain('/var/data')

    mode = '503_maint'
    const errMaint = await expectServiceError(
      client.fetchPrivateMediaBlob('/images/2026/a.png'),
    )
    expect(errMaint.status).toBe(503)
    expect(errMaint.kind).toBe('maintenance')
    expect(errMaint.code).toBe('maintenance_mode')
    expect(errMaint.message).not.toContain('secret-restore-lock')

    mode = '503_raw'
    const err503 = await expectServiceError(
      client.fetchPrivateMediaBlob('/images/2026/a.png'),
    )
    expect(err503.status).toBe(503)
    expect(err503.kind).toBe('unavailable')
    expect(err503.message).not.toContain('pass123')
    expect(err503.message).not.toContain('nas.internal')
  })

  it('会话切代后丢弃迟到响应且不泄漏 Blob URL；revokeAllActivePrivateMediaUrls 统一回收全部残留 URL', async () => {
    let epoch = 1
    const gate = deferred<Response>()
    const client = createPrivateMediaClient({
      apiBase: '',
      getSessionEpoch: () => epoch,
      fetchImpl: vi.fn<typeof fetch>(() => gate.promise),
    })

    const inflight = client.fetchPrivateMediaBlob('/images/2026/late.png')
    // 请求尚未返回时切换会话代次
    epoch = 2
    gate.resolve(imageResponse('image/png'))

    const err = await inflight.catch((e: unknown) => e)
    expect(isAbortError(err)).toBe(true)
    expect(createdUrls).toHaveLength(0)
    expect(getActivePrivateMediaUrlCount()).toBe(0)

    // 正常创建多个 Blob URL 后调用统一释放
    const instantClient = createPrivateMediaClient({
      apiBase: '',
      getSessionEpoch: () => epoch,
      fetchImpl: vi.fn<typeof fetch>(async () => imageResponse('image/png')),
    })
    const a = await instantClient.fetchPrivateMediaBlob('/images/2026/1.png')
    const b = await instantClient.fetchPrivateMediaBlob('/images/2026/2.png')
    expect(getActivePrivateMediaUrlCount()).toBe(2)

    revokeAllActivePrivateMediaUrls()
    expect(getActivePrivateMediaUrlCount()).toBe(0)
    expect(revokedUrls).toContain(a.objectUrl)
    expect(revokedUrls).toContain(b.objectUrl)
  })

  it('thumbnail 队列严格限制最大并发 6，original 通道高优不饿死，排队期间取消直接出队且零 fetch', async () => {
    expect(DEFAULT_THUMBNAIL_CONCURRENCY).toBe(6)

    const gates = new Map<string, ReturnType<typeof deferred<Response>>>()
    let currentInFlight = 0
    let maxObservedThumbInFlight = 0
    const startedUrls: string[] = []

    const fetchMock = vi.fn<typeof fetch>((input) => {
      const url = String(input)
      startedUrls.push(url)
      const isThumb = url.includes('/image-thumbnails/')
      if (isThumb) {
        currentInFlight += 1
        maxObservedThumbInFlight = Math.max(
          maxObservedThumbInFlight,
          currentInFlight,
        )
      }
      const gate = deferred<Response>()
      gates.set(url, gate)
      return gate.promise.finally(() => {
        if (isThumb) {
          currentInFlight -= 1
        }
      })
    })

    const client = createPrivateMediaClient({
      apiBase: '',
      fetchImpl: fetchMock,
    })

    // 连续发起 8 个缩略图请求：前 6 个并发执行，第 7、8 个排队
    const queuedController = new AbortController()
    const thumbPromises = Array.from({ length: 8 }, (_, idx) =>
      client.fetchPrivateMediaBlob(
        `/image-thumbnails/2026/t-${idx}.png`,
        idx === 6
          ? { kind: 'thumbnail', signal: queuedController.signal }
          : { kind: 'thumbnail' },
      ),
    )

    // 让微任务排空
    await Promise.resolve()
    await Promise.resolve()
    expect(maxObservedThumbInFlight).toBe(6)
    expect(startedUrls).toHaveLength(6)
    expect(startedUrls).not.toContain('/image-thumbnails/2026/t-6.png')
    expect(startedUrls).not.toContain('/image-thumbnails/2026/t-7.png')

    // 此时发起 original 原图请求：即使 6 个缩略图全满阻塞，original 必须立即启动不饿死
    const origPromise = client.fetchPrivateMediaBlob('/images/2026/hero.png', {
      kind: 'original',
    })
    await Promise.resolve()
    await Promise.resolve()
    expect(startedUrls).toContain('/images/2026/hero.png')

    // 取消尚在排队的第 7 个缩略图：立即出队抛 AbortError，永不触发 fetch
    queuedController.abort()
    const abortedErr = await thumbPromises[6]!.catch((e: unknown) => e)
    expect(isAbortError(abortedErr)).toBe(true)

    // 先完成原图
    gates.get('/images/2026/hero.png')!.resolve(imageResponse('image/png'))
    const origResult = await origPromise
    expect(origResult.contentType).toBe('image/png')
    origResult.revoke()

    // 逐个完成前 6 个缩略图，验证第 8 个启动而第 7 个始终未发请求
    for (let idx = 0; idx < 6; idx += 1) {
      gates
        .get(`/image-thumbnails/2026/t-${idx}.png`)!
        .resolve(imageResponse('image/png'))
    }
    await Promise.resolve()
    await Promise.resolve()
    await new Promise((r) => setTimeout(r, 0))

    expect(startedUrls).toContain('/image-thumbnails/2026/t-7.png')
    expect(startedUrls).not.toContain('/image-thumbnails/2026/t-6.png')
    gates
      .get('/image-thumbnails/2026/t-7.png')!
      .resolve(imageResponse('image/png'))

    const results = await Promise.all(
      thumbPromises.filter((_, idx) => idx !== 6),
    )
    expect(results).toHaveLength(7)
    expect(maxObservedThumbInFlight).toBe(6)
    for (const r of results) r.revoke()
    expect(getActivePrivateMediaUrlCount()).toBe(0)
  })
})

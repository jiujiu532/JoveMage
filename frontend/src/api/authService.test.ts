import { QueryClient } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ConsoleServiceError } from '@/contracts/console'
import {
  clearOpsHandoff,
  consumeOpsHandoff,
  peekOpsHandoffTargetPath,
  setOpsHandoff,
} from '@/lib/opsHandoff'
import { CrossOriginAdminApiError } from '@/lib/runtimePaths'
import { createRealAuthRuntime, createRealAuthService } from './authService'
import { createAdminHttpClient, isAbortError } from './http'
import {
  getActivePrivateMediaUrlCount,
  revokeAllActivePrivateMediaUrls,
} from './mediaBinary'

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

function textResponse(
  body: string,
  init?: { status?: number; headers?: Record<string, string> },
): Response {
  return new Response(body, {
    status: init?.status ?? 200,
    headers: new Headers(init?.headers ?? {}),
  })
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

function createAbortablePendingFetch(onCall?: (url: string, init?: RequestInit) => void) {
  return vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    onCall?.(String(input), init)
    return new Promise<Response>((_resolve, reject) => {
      const signal = init?.signal
      if (signal?.aborted) {
        reject(new DOMException('aborted', 'AbortError'))
        return
      }
      signal?.addEventListener(
        'abort',
        () => reject(new DOMException('aborted', 'AbortError')),
        { once: true },
      )
    })
  })
}

function createQueryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
}

async function flushMicrotasks(rounds = 6): Promise<void> {
  for (let i = 0; i < rounds; i += 1) {
    await Promise.resolve()
  }
}

describe('createAdminHttpClient (same-origin, headers, errors, timeout, 401 hook)', () => {
  it('rejects cross-origin VITE_API_URL and accepts same-origin prefix URL', async () => {
    expect(() =>
      createAdminHttpClient({
        envApiUrl: 'https://evil.example.test/api',
        currentOrigin: 'https://console.example.test',
      }),
    ).toThrow(CrossOriginAdminApiError)

    expect(() =>
      createAdminHttpClient({
        envApiUrl: 'http://127.0.0.1:9999',
        currentOrigin: 'http://127.0.0.1:8080',
      }),
    ).toThrow(CrossOriginAdminApiError)

    const fetchMock = vi.fn<typeof fetch>(async () =>
      jsonResponse({ installed: true, needs_setup: false }),
    )
    const client = createAdminHttpClient({
      envApiUrl: 'https://console.example.test/jovemage',
      currentOrigin: 'https://console.example.test',
      fetchImpl: fetchMock,
    })

    expect(client.apiBase).toBe('/jovemage')
    await client.get('/auth/setup')
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/jovemage/auth/setup')
  })

  it('enforces credentials same-origin, cache no-store, CSRF only on writes, and never sets Origin or Authorization', async () => {
    const fetchMock = vi.fn<typeof fetch>(async () => jsonResponse({ ok: true }))
    const client = createAdminHttpClient({
      apiBase: '',
      fetchImpl: fetchMock,
    })

    await client.get('/api/channels')
    await client.post('/auth/logout', { csrfToken: 'csrf-secret-xyz' })

    const getInit = fetchMock.mock.calls[0]?.[1]
    const getHeaders = new Headers(getInit?.headers)
    expect(getInit?.credentials).toBe('same-origin')
    expect(getInit?.cache).toBe('no-store')
    expect(getHeaders.get('Accept')).toBe('application/json')
    expect(getHeaders.get('X-CSRF-Token')).toBeNull()
    expect(getHeaders.get('Origin')).toBeNull()
    expect(getHeaders.get('Authorization')).toBeNull()

    const postInit = fetchMock.mock.calls[1]?.[1]
    const postHeaders = new Headers(postInit?.headers)
    expect(postInit?.credentials).toBe('same-origin')
    expect(postInit?.cache).toBe('no-store')
    expect(postInit?.body).toBeUndefined()
    expect(postHeaders.get('Content-Type')).toBeNull()
    expect(postHeaders.get('X-CSRF-Token')).toBe('csrf-secret-xyz')
    expect(postHeaders.get('Origin')).toBeNull()
    expect(postHeaders.get('Authorization')).toBeNull()
  })

  it('maps reverse-proxy HTML 502 safely without echoing raw body or query keyword', async () => {
    const fetchMock = vi.fn(async () =>
      textResponse('<html><body>502 Bad Gateway internal-host:10.9.8.7</body></html>', {
        status: 502,
      }),
    )
    const client = createAdminHttpClient({
      apiBase: '',
      fetchImpl: fetchMock,
    })

    let caught: unknown
    try {
      await client.get('/api/accounts', {
        query: { keyword: 'private-search-token' },
      })
    } catch (err) {
      caught = err
    }

    expect(caught).toBeInstanceOf(ConsoleServiceError)
    const serviceErr = caught as ConsoleServiceError
    expect(serviceErr.status).toBe(502)
    expect(serviceErr.kind).toBe('unavailable')
    const serialized = JSON.stringify({
      message: serviceErr.message,
      code: serviceErr.code,
      stack: serviceErr.stack,
    })
    expect(serialized).not.toContain('internal-host')
    expect(serialized).not.toContain('10.9.8.7')
    expect(serialized).not.toContain('private-search-token')
  })

  it('distinguishes caller AbortError from timeout network_unknown with outcomeUnknown=true', async () => {
    const callerController = new AbortController()
    const abortFetch = createAbortablePendingFetch()
    const clientA = createAdminHttpClient({
      apiBase: '',
      fetchImpl: abortFetch,
      readTimeoutMs: 5_000,
    })

    const reqPromise = clientA.get('/api/channels', {
      signal: callerController.signal,
    })
    callerController.abort()
    let callerErr: unknown
    try {
      await reqPromise
    } catch (err) {
      callerErr = err
    }
    expect(isAbortError(callerErr)).toBe(true)
    expect(callerErr).not.toBeInstanceOf(ConsoleServiceError)

    const timeoutFetch = createAbortablePendingFetch()
    const clientB = createAdminHttpClient({
      apiBase: '',
      fetchImpl: timeoutFetch,
      readTimeoutMs: 15,
    })

    let timeoutErr: unknown
    try {
      await clientB.get('/api/channels')
    } catch (err) {
      timeoutErr = err
    }
    expect(timeoutErr).toBeInstanceOf(ConsoleServiceError)
    expect((timeoutErr as ConsoleServiceError).kind).toBe('network_unknown')
    expect((timeoutErr as ConsoleServiceError).outcomeUnknown).toBe(true)
  })

  it('exempts /auth/* and /api/auth/password invalid_credentials from generic 401 hook while invoking it on protected APIs', async () => {
    const onUnauthorized = vi.fn()
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url === '/api/auth/password') {
        return jsonResponse(
          { detail: { code: 'invalid_credentials', error: '当前密码错误' } },
          { status: 401 },
        )
      }
      return jsonResponse(
        { detail: { code: 'unauthorized', error: '未登录' } },
        { status: 401 },
      )
    })

    const client = createAdminHttpClient({
      apiBase: '',
      fetchImpl: fetchMock,
      getSessionEpoch: () => 7,
      onUnauthorized,
    })

    await expect(client.get('/auth/setup')).rejects.toBeInstanceOf(ConsoleServiceError)
    await expect(client.get('/auth/status')).rejects.toBeInstanceOf(ConsoleServiceError)
    await expect(client.post('/auth/login', { body: { password: 'x' } })).rejects.toBeInstanceOf(ConsoleServiceError)
    await expect(client.post('/auth/logout')).rejects.toBeInstanceOf(ConsoleServiceError)
    await expect(
      client.post('/api/auth/password', {
        body: { current_password: 'old', new_password: 'new' },
        csrfToken: 'tok',
      }),
    ).rejects.toBeInstanceOf(ConsoleServiceError)

    expect(onUnauthorized).not.toHaveBeenCalled()

    await expect(client.get('/api/accounts/summary')).rejects.toBeInstanceOf(
      ConsoleServiceError,
    )
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
    expect(onUnauthorized).toHaveBeenCalledWith(7)
  })
})

describe('createRealAuthService & createRealAuthRuntime', () => {
  beforeEach(() => {
    window.localStorage.clear()
    window.sessionStorage.clear()
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('coalesces concurrent initialize calls and handles setup -> status authenticated lifecycle without exposing CSRF', async () => {
    const qc = createQueryClient()
    const setupGate = deferred<Response>()
    const calls: string[] = []

    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = String(input)
      calls.push(url)
      if (url === '/auth/setup') return setupGate.promise
      if (url === '/auth/status') {
        return Promise.resolve(
          jsonResponse({
            ok: true,
            authenticated: true,
            csrf_token: 'private-csrf-memory-only-001',
            version: '1.2.3',
          }),
        )
      }
      return Promise.reject(new Error(`unexpected url ${url}`))
    })

    const auth = createRealAuthService(qc, {
      apiBase: '',
      fetchImpl: fetchMock,
    })

    const p1 = auth.initialize()
    const p2 = auth.initialize()
    expect(auth.getSession().phase).toBe('checking')

    setupGate.resolve(jsonResponse({ installed: true, needs_setup: false }))
    const [s1, s2] = await Promise.all([p1, p2])

    expect(calls).toEqual(['/auth/setup', '/auth/status'])
    expect(s1.phase).toBe('authenticated')
    expect(s2.phase).toBe('authenticated')
    expect(s1.authenticated).toBe(true)
    expect(s1.version).toBe('1.2.3')

    // 私有 CSRF 绝不进入 AuthSession、storage 或 QueryClient
    expect(JSON.stringify(auth.getSession())).not.toContain(
      'private-csrf-memory-only-001',
    )
    expect(window.localStorage.length).toBe(0)
    expect(window.sessionStorage.length).toBe(0)
    expect(qc.getQueryCache().getAll()).toHaveLength(0)

    // 非 force 再次 initialize 直接返回当前会话，不重复请求
    await auth.initialize()
    expect(calls).toEqual(['/auth/setup', '/auth/status'])
  })

  it('handles GET /auth/setup states (needs_setup, interrupted, contradictory, invalid JSON, 503) without calling /auth/status', async () => {
    const scenarios: Array<{
      name: string
      response: Response
      expectedPhase: string
      expectedSetupState: string
    }> = [
      {
        name: 'needs_setup',
        response: jsonResponse({
          installed: false,
          needs_setup: true,
          database: {
            backend: 'sqlite',
            backend_managed_by_env: false,
            dsn_managed_by_env: false,
            supported_backends: ['sqlite', 'mysql', 'postgres'],
          },
        }),
        expectedPhase: 'setup_required',
        expectedSetupState: 'needs_setup',
      },
      {
        name: 'interrupted',
        response: jsonResponse({
          installed: false,
          needs_setup: false,
          interrupted: true,
        }),
        expectedPhase: 'setup_interrupted',
        expectedSetupState: 'interrupted',
      },
      {
        name: 'contradictory installed+needs_setup',
        response: jsonResponse({
          installed: true,
          needs_setup: true,
        }),
        expectedPhase: 'error',
        expectedSetupState: 'error',
      },
      {
        name: 'invalid JSON',
        response: textResponse('<html>not-json</html>', { status: 200 }),
        expectedPhase: 'error',
        expectedSetupState: 'error',
      },
      {
        name: '503 maintenance_mode',
        response: jsonResponse(
          { detail: { code: 'maintenance_mode', error: '维护中' } },
          { status: 503 },
        ),
        expectedPhase: 'error',
        expectedSetupState: 'error',
      },
    ]

    for (const sc of scenarios) {
      const qc = createQueryClient()
      const calledUrls: string[] = []
      const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
        calledUrls.push(String(input))
        return sc.response.clone()
      })
      const auth = createRealAuthService(qc, {
        apiBase: '',
        fetchImpl: fetchMock,
      })

      const res = await auth.initialize()
      expect(res.phase, sc.name).toBe(sc.expectedPhase)
      expect(res.setup.state, sc.name).toBe(sc.expectedSetupState)
      expect(res.authenticated, sc.name).toBe(false)
      expect(calledUrls, sc.name).toEqual(['/auth/setup'])
      if (sc.expectedPhase === 'error') {
        expect(res.bootError, sc.name).not.toBeNull()
      }
    }
  })

  it('handles GET /auth/status 200 authenticated=false, missing csrf_token, 503 setup_required recheck, and 503 maintenance_mode', async () => {
    // 1. 200 { ok: false, authenticated: false } 绝不放行
    {
      const auth = createRealAuthService(createQueryClient(), {
        apiBase: '',
        fetchImpl: vi.fn(async (input: RequestInfo | URL) => {
          if (String(input) === '/auth/setup') {
            return jsonResponse({ installed: true, needs_setup: false })
          }
          return jsonResponse({ ok: false, authenticated: false })
        }),
      })
      const s = await auth.initialize()
      expect(s.phase).toBe('unauthenticated')
      expect(s.authenticated).toBe(false)
    }

    // 2. authenticated=true 但缺失 csrf_token 必须拒绝放行
    {
      const auth = createRealAuthService(createQueryClient(), {
        apiBase: '',
        fetchImpl: vi.fn(async (input: RequestInfo | URL) => {
          if (String(input) === '/auth/setup') {
            return jsonResponse({ installed: true, needs_setup: false })
          }
          return jsonResponse({
            ok: true,
            authenticated: true,
            version: '1.0.0',
          })
        }),
      })
      const s = await auth.initialize()
      expect(s.phase).toBe('error')
      expect(s.authenticated).toBe(false)
      expect(s.bootError?.code).toBe('invalid_auth_status')
    }

    // 3. /auth/status 503 setup_required -> 回检 /auth/setup 进入 setup_required
    {
      let setupAttempt = 0
      const urls: string[] = []
      const auth = createRealAuthService(createQueryClient(), {
        apiBase: '',
        fetchImpl: vi.fn(async (input: RequestInfo | URL) => {
          const url = String(input)
          urls.push(url)
          if (url === '/auth/setup') {
            setupAttempt += 1
            if (setupAttempt === 1) {
              return jsonResponse({ installed: true, needs_setup: false })
            }
            return jsonResponse({
              installed: false,
              needs_setup: true,
              database: {
                backend: 'sqlite',
                backend_managed_by_env: false,
                dsn_managed_by_env: false,
                supported_backends: ['sqlite'],
              },
            })
          }
          return jsonResponse(
            { detail: { code: 'setup_required', error: '未安装' } },
            { status: 503 },
          )
        }),
      })
      const s = await auth.initialize()
      expect(urls).toEqual(['/auth/setup', '/auth/status', '/auth/setup'])
      expect(s.phase).toBe('setup_required')
    }

    // 4. /auth/status 503 maintenance_mode -> 进入 error，绝不误跳 setup
    {
      const urls: string[] = []
      const auth = createRealAuthService(createQueryClient(), {
        apiBase: '',
        fetchImpl: vi.fn(async (input: RequestInfo | URL) => {
          const url = String(input)
          urls.push(url)
          if (url === '/auth/setup') {
            return jsonResponse({ installed: true, needs_setup: false })
          }
          return jsonResponse(
            { detail: { code: 'maintenance_mode', error: '维护态' } },
            { status: 503 },
          )
        }),
      })
      const s = await auth.initialize()
      expect(urls).toEqual(['/auth/setup', '/auth/status'])
      expect(s.phase).toBe('error')
      expect(s.bootError?.kind).toBe('maintenance')
    }
  })

  it('handles login 401, 429 Retry-After, 503 setup_required, and success epoch/cache reset with memory-only CSRF', async () => {
    const qc = createQueryClient()
    qc.setQueryData(['stale-cache'], { foo: 'bar' })

    let loginCount = 0
    const observedHeaders: Headers[] = []
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      observedHeaders.push(new Headers(init?.headers))

      if (url === '/auth/login') {
        loginCount += 1
        if (loginCount === 1) {
          return jsonResponse(
            { detail: { code: 'invalid_credentials', error: '密码错误' } },
            { status: 401 },
          )
        }
        if (loginCount === 2) {
          return jsonResponse(
            { detail: { code: 'rate_limited', error: '过于频繁' } },
            { status: 429, headers: { 'Retry-After': '42' } },
          )
        }
        if (loginCount === 3) {
          return jsonResponse(
            { detail: { code: 'setup_required', error: '尚未安装' } },
            { status: 503 },
          )
        }
        return jsonResponse({
          ok: true,
          authenticated: true,
          csrf_token: 'login-csrf-token-999',
          version: '2.0.0',
        })
      }

      if (url === '/auth/setup') {
        return jsonResponse({
          installed: false,
          needs_setup: true,
          database: {
            backend: 'sqlite',
            backend_managed_by_env: false,
            dsn_managed_by_env: false,
            supported_backends: ['sqlite'],
          },
        })
      }

      if (url === '/auth/logout') {
        return jsonResponse({ ok: true })
      }

      throw new Error(`unexpected ${url}`)
    })

    const auth = createRealAuthService(qc, {
      apiBase: '',
      fetchImpl: fetchMock,
    })

    // 401 invalid_credentials
    await expect(auth.login('wrong-pwd-secret')).rejects.toMatchObject({
      kind: 'invalid_credentials',
      status: 401,
      code: 'invalid_credentials',
    })

    // 429 rate_limited 保留 Retry-After
    await expect(auth.login('wrong-pwd-2')).rejects.toMatchObject({
      kind: 'rate_limited',
      status: 429,
      code: 'rate_limited',
      retryAfterSeconds: 42,
    })

    // 503 setup_required 触发 recheckSetup
    await expect(auth.login('any-pwd')).rejects.toMatchObject({
      kind: 'setup_required',
      status: 503,
      code: 'setup_required',
    })
    expect(auth.getSession().phase).toBe('setup_required')

    // 登录成功
    const prevEpoch = auth.getSession().sessionEpoch
    const loggedIn = await auth.login('correct-pwd')
    expect(loggedIn.phase).toBe('authenticated')
    expect(loggedIn.authenticated).toBe(true)
    expect(loggedIn.version).toBe('2.0.0')
    expect(loggedIn.sessionEpoch).toBe(prevEpoch + 1)
    expect(qc.getQueryData(['stale-cache'])).toBeUndefined()
    expect(JSON.stringify(loggedIn)).not.toContain('login-csrf-token-999')
    expect(window.localStorage.length).toBe(0)

    // 验证后续 logout 确实使用了私有内存 CSRF，且无 Origin / Authorization
    const out = await auth.logout()
    expect(out.status).toBe('logged_out')
    const logoutHeaders = observedHeaders[observedHeaders.length - 1]!
    expect(logoutHeaders.get('X-CSRF-Token')).toBe('login-csrf-token-999')
    expect(logoutHeaders.get('Origin')).toBeNull()
    expect(logoutHeaders.get('Authorization')).toBeNull()
  })

  it('handles logout: success, 401 already-expired cleanup, 403 honest rejection, and timeout session_uncertain with 0 retries', async () => {
    // 1. 401 已失效 -> 清理并返回 logged_out
    {
      const qc = createQueryClient()
      qc.setQueryData(['accounts'], [{ id: 'a1' }])
      const auth = createRealAuthService(qc, {
        apiBase: '',
        fetchImpl: vi.fn(async (input: RequestInfo | URL) => {
          const url = String(input)
          if (url === '/auth/login') {
            return jsonResponse({
              ok: true,
              authenticated: true,
              csrf_token: 'tok-1',
              version: '1.0.0',
            })
          }
          return jsonResponse(
            { detail: { code: 'unauthorized', error: 'expired' } },
            { status: 401 },
          )
        }),
      })
      await auth.login('pwd')
      qc.setQueryData(['accounts'], [{ id: 'a2' }])
      const res = await auth.logout()
      expect(res.status).toBe('logged_out')
      expect(auth.getSession().phase).toBe('unauthenticated')
      expect(auth.getSession().authenticated).toBe(false)
      expect(qc.getQueryCache().getAll()).toHaveLength(0)
    }

    // 2. 403 csrf_invalid -> 绝不谎报已退出，保持 authenticated
    {
      const qc = createQueryClient()
      const auth = createRealAuthService(qc, {
        apiBase: '',
        fetchImpl: vi.fn(async (input: RequestInfo | URL) => {
          const url = String(input)
          if (url === '/auth/login') {
            return jsonResponse({
              ok: true,
              authenticated: true,
              csrf_token: 'tok-2',
              version: '1.0.0',
            })
          }
          return jsonResponse(
            { detail: { code: 'csrf_invalid', error: 'CSRF 无效' } },
            { status: 403 },
          )
        }),
      })
      await auth.login('pwd')
      const epochBefore = auth.getSession().sessionEpoch
      const res = await auth.logout()
      expect(res.status).toBe('rejected')
      expect(res.error?.kind).toBe('csrf_or_origin')
      expect(auth.getSession().phase).toBe('authenticated')
      expect(auth.getSession().authenticated).toBe(true)
      expect(auth.getSession().sessionEpoch).toBe(epochBefore)
    }

    // 3. 超时/断网 -> 零自动重放，清空缓存并切入 session_uncertain，支持 recheckSession 恢复
    {
      const qc = createQueryClient()
      let logoutCalls = 0
      const auth = createRealAuthService(qc, {
        apiBase: '',
        writeTimeoutMs: 15,
        fetchImpl: vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
          const url = String(input)
          if (url === '/auth/login') {
            return Promise.resolve(
              jsonResponse({
                ok: true,
                authenticated: true,
                csrf_token: 'tok-3',
                version: '1.0.0',
              }),
            )
          }
          if (url === '/auth/logout') {
            logoutCalls += 1
            return new Promise<Response>((_res, rej) => {
              init?.signal?.addEventListener(
                'abort',
                () => rej(new DOMException('timeout', 'AbortError')),
                { once: true },
              )
            })
          }
          if (url === '/auth/setup') {
            return Promise.resolve(
              jsonResponse({ installed: true, needs_setup: false }),
            )
          }
          if (url === '/auth/status') {
            return Promise.resolve(
              jsonResponse({ ok: false, authenticated: false }),
            )
          }
          return Promise.reject(new Error(`unexpected ${url}`))
        }),
      })

      await auth.login('pwd')
      qc.setQueryData(['pool'], { total: 5 })
      const epochBefore = auth.getSession().sessionEpoch
      const res = await auth.logout()

      expect(logoutCalls).toBe(1)
      expect(res.status).toBe('unknown')
      expect(res.error?.outcomeUnknown).toBe(true)
      expect(auth.getSession().phase).toBe('session_uncertain')
      expect(auth.getSession().authenticated).toBe(false)
      expect(auth.getSession().uncertainReason).toContain('退出请求结果未知')
      expect(auth.getSession().sessionEpoch).toBe(epochBefore + 1)
      expect(qc.getQueryCache().getAll()).toHaveLength(0)

      // 只读重检后恢复至 unauthenticated
      const recovered = await auth.recheckSession()
      expect(recovered.phase).toBe('unauthenticated')
      expect(recovered.uncertainReason).toBeNull()
    }
  })

  it('handles changePassword: 401 invalid_credentials stays logged in, defers concurrent 401 and verifies afterward, success clears cache, timeout enters session_uncertain', async () => {
    // 1. 401 invalid_credentials + 在途并发 401：先不登出，结束后核实 /auth/status 确已失效才登出
    {
      const qc = createQueryClient()
      const pwGate = deferred<Response>()
      const redirectHandler = vi.fn()
      const statusCalls: string[] = []

      const runtime = createRealAuthRuntime(qc, {
        apiBase: '',
        fetchImpl: vi.fn((input: RequestInfo | URL) => {
          const url = String(input)
          if (url === '/auth/login') {
            return Promise.resolve(
              jsonResponse({
                ok: true,
                authenticated: true,
                csrf_token: 'csrf-pw-1',
                version: '1.0.0',
              }),
            )
          }
          if (url === '/api/auth/password') {
            return pwGate.promise
          }
          if (url === '/api/accounts/summary') {
            return Promise.resolve(
              jsonResponse(
                { detail: { code: 'unauthorized', error: 'expired' } },
                { status: 401 },
              ),
            )
          }
          if (url === '/auth/status') {
            statusCalls.push(url)
            return Promise.resolve(
              jsonResponse({ ok: false, authenticated: false }),
            )
          }
          return Promise.reject(new Error(`unexpected ${url}`))
        }),
      })

      runtime.auth.setUnauthorizedRedirectHandler?.(redirectHandler)
      await runtime.auth.login('current-pwd')

      // 启动改密（挂起中）
      const pwPromise = runtime.auth.changePassword!({
        currentPassword: 'wrong-password',
        newPassword: 'new-strong-password',
      })
      await flushMicrotasks()

      // 改密在途期间其他受保护请求返回 401：应暂缓跳转！
      await expect(
        runtime.protectedGet('/api/accounts/summary'),
      ).rejects.toBeInstanceOf(ConsoleServiceError)
      expect(runtime.auth.getSession().phase).toBe('authenticated')
      expect(redirectHandler).not.toHaveBeenCalled()

      // 改密返回 401 invalid_credentials：先同步抛错（不直接按改密失败登出）
      pwGate.resolve(
        jsonResponse(
          { detail: { code: 'invalid_credentials', error: '当前密码错误' } },
          { status: 401 },
        ),
      )
      await expect(pwPromise).rejects.toMatchObject({
        kind: 'invalid_credentials',
        status: 401,
        code: 'invalid_credentials',
      })

      // 异步核实 /auth/status 确认已过期后才触发登出与单次 redirect
      await flushMicrotasks(10)
      expect(statusCalls).toEqual(['/auth/status'])
      expect(runtime.auth.getSession().phase).toBe('unauthenticated')
      expect(redirectHandler).toHaveBeenCalledTimes(1)
    }

    // 2. 纯 401 invalid_credentials（无并发 401）绝不登出，也不调用 /auth/status
    {
      const qc = createQueryClient()
      const redirectHandler = vi.fn()
      const urls: string[] = []
      const runtime = createRealAuthRuntime(qc, {
        apiBase: '',
        fetchImpl: vi.fn(async (input: RequestInfo | URL) => {
          const url = String(input)
          urls.push(url)
          if (url === '/auth/login') {
            return jsonResponse({
              ok: true,
              authenticated: true,
              csrf_token: 'csrf-pw-2',
              version: '1.0.0',
            })
          }
          return jsonResponse(
            { detail: { code: 'invalid_credentials', error: '当前密码错误' } },
            { status: 401 },
          )
        }),
      })
      runtime.auth.setUnauthorizedRedirectHandler?.(redirectHandler)
      await runtime.auth.login('current-pwd')

      await expect(
        runtime.auth.changePassword!({
          currentPassword: 'wrong',
          newPassword: 'new-password-123',
        }),
      ).rejects.toMatchObject({
        kind: 'invalid_credentials',
        status: 401,
      })

      await flushMicrotasks()
      expect(runtime.auth.getSession().phase).toBe('authenticated')
      expect(runtime.auth.getSession().authenticated).toBe(true)
      expect(redirectHandler).not.toHaveBeenCalled()
      expect(urls).toEqual(['/auth/login', '/api/auth/password'])
    }

    // 3. 改密成功：丢弃暂缓的 401，清空缓存与代次，展示改密成功通知
    {
      const qc = createQueryClient()
      const pwGate = deferred<Response>()
      const redirectHandler = vi.fn()
      const capturedHeadersList: Headers[] = []

      const runtime = createRealAuthRuntime(qc, {
        apiBase: '',
        fetchImpl: vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
          const url = String(input)
          if (url === '/auth/login') {
            return Promise.resolve(
              jsonResponse({
                ok: true,
                authenticated: true,
                csrf_token: 'csrf-pw-3',
                version: '1.0.0',
              }),
            )
          }
          if (url === '/api/auth/password') {
            capturedHeadersList.push(new Headers(init?.headers))
            return pwGate.promise
          }
          return Promise.resolve(
            jsonResponse(
              { detail: { code: 'unauthorized', error: 'expired' } },
              { status: 401 },
            ),
          )
        }),
      })

      runtime.auth.setUnauthorizedRedirectHandler?.(redirectHandler)
      await runtime.auth.login('old-pwd')
      qc.setQueryData(['accounts'], [{ id: 'acc-1' }])
      const epochBefore = runtime.auth.getSession().sessionEpoch

      const pwPromise = runtime.auth.changePassword!({
        currentPassword: 'old-pwd',
        newPassword: 'brand-new-password',
      })
      await flushMicrotasks()

      await expect(runtime.protectedGet('/api/channels')).rejects.toBeInstanceOf(
        ConsoleServiceError,
      )

      pwGate.resolve(jsonResponse({ ok: true }))
      await pwPromise

      const capturedHeaders = capturedHeadersList[0]
      expect(capturedHeaders?.get('X-CSRF-Token')).toBe('csrf-pw-3')
      expect(capturedHeaders?.get('Origin')).toBeNull()
      expect(capturedHeaders?.get('Authorization')).toBeNull()
      expect(runtime.auth.getSession().phase).toBe('unauthenticated')
      expect(runtime.auth.getSession().authenticated).toBe(false)
      expect(runtime.auth.getSession().sessionEpoch).toBe(epochBefore + 1)
      expect(runtime.auth.getSession().sessionNotice).toContain('管理员密码已更新')
      expect(qc.getQueryCache().getAll()).toHaveLength(0)
      expect(redirectHandler).not.toHaveBeenCalled()
    }

    // 4. 改密超时：零自动重放、推进代次清缓存、切入 session_uncertain
    {
      const qc = createQueryClient()
      let postCalls = 0
      const runtime = createRealAuthRuntime(qc, {
        apiBase: '',
        writeTimeoutMs: 15,
        fetchImpl: vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
          const url = String(input)
          if (url === '/auth/login') {
            return Promise.resolve(
              jsonResponse({
                ok: true,
                authenticated: true,
                csrf_token: 'csrf-pw-4',
                version: '1.0.0',
              }),
            )
          }
          postCalls += 1
          return new Promise<Response>((_res, rej) => {
            init?.signal?.addEventListener(
              'abort',
              () => rej(new DOMException('timeout', 'AbortError')),
              { once: true },
            )
          })
        }),
      })

      await runtime.auth.login('old-pwd')
      qc.setQueryData(['overview'], { total: 9 })

      await expect(
        runtime.auth.changePassword!({
          currentPassword: 'old-pwd',
          newPassword: 'new-pwd-999',
        }),
      ).rejects.toMatchObject({
        kind: 'network_unknown',
        outcomeUnknown: true,
      })

      expect(postCalls).toBe(1)
      expect(runtime.auth.getSession().phase).toBe('session_uncertain')
      expect(runtime.auth.getSession().authenticated).toBe(false)
      expect(runtime.auth.getSession().uncertainReason).toContain('修改密码请求结果未知')
      expect(qc.getQueryCache().getAll()).toHaveLength(0)
    }
  })

  it('deduplicates concurrent 401 redirects per epoch and drops stale epoch 401 and stale 200 responses after re-login', async () => {
    const qc = createQueryClient()
    const redirectHandler = vi.fn()
    const staleSuccessGate = deferred<Response>()
    const stale401Gate = deferred<Response>()

    let mode: 'concurrent-401' | 'stale-test' = 'concurrent-401'

    const runtime = createRealAuthRuntime(qc, {
      apiBase: '',
      fetchImpl: vi.fn((input: RequestInfo | URL) => {
        const url = String(input)
        if (url === '/auth/login') {
          return Promise.resolve(
            jsonResponse({
              ok: true,
              authenticated: true,
              csrf_token: 'csrf-epoch-test',
              version: '1.0.0',
            }),
          )
        }
        if (url === '/auth/logout') {
          return Promise.resolve(jsonResponse({ ok: true }))
        }
        if (mode === 'concurrent-401') {
          return Promise.resolve(
            jsonResponse(
              { detail: { code: 'unauthorized', error: 'expired' } },
              { status: 401 },
            ),
          )
        }
        if (url === '/api/accounts/summary') return staleSuccessGate.promise
        if (url === '/api/channels') return stale401Gate.promise
        return Promise.reject(new Error(`unexpected ${url}`))
      }),
    })

    runtime.auth.setUnauthorizedRedirectHandler?.(redirectHandler)
    await runtime.auth.login('pwd')
    qc.setQueryData(['accounts'], [{ id: 'old' }])
    const epochBefore401 = runtime.auth.getSession().sessionEpoch

    // 同一代次并发 3 个受保护 GET 同时 401 -> 仅触发 1 次 redirect 与 1 次代次推进
    await Promise.allSettled([
      runtime.protectedGet('/api/accounts/summary'),
      runtime.protectedGet('/api/channels'),
      runtime.protectedGet('/api/logs'),
    ])

    expect(redirectHandler).toHaveBeenCalledTimes(1)
    expect(runtime.auth.getSession().phase).toBe('unauthenticated')
    expect(runtime.auth.getSession().sessionEpoch).toBe(epochBefore401 + 1)
    expect(qc.getQueryCache().getAll()).toHaveLength(0)

    // 重新登录进入新代次，验证旧代次迟到 200 与迟到 401 均被丢弃且绝不踢掉新会话
    mode = 'stale-test'
    await runtime.auth.login('pwd')
    const oldSessionEpoch = runtime.auth.getSession().sessionEpoch

    const slowSuccessReq = runtime.protectedGet('/api/accounts/summary')
    const slow401Req = runtime.protectedGet('/api/channels')
    await flushMicrotasks()

    // 主动登出并重新登录，进入全新代次
    await runtime.auth.logout()
    await runtime.auth.login('pwd')
    const newSessionEpoch = runtime.auth.getSession().sessionEpoch
    expect(newSessionEpoch).toBeGreaterThan(oldSessionEpoch)

    // 旧代次迟到 200 必须抛出 AbortError 丢弃
    staleSuccessGate.resolve(jsonResponse({ stale: true }))
    let staleSuccessErr: unknown
    try {
      await slowSuccessReq
    } catch (err) {
      staleSuccessErr = err
    }
    expect(isAbortError(staleSuccessErr)).toBe(true)

    // 旧代次迟到 401 必须被忽略，绝不能踢掉当前新会话！
    stale401Gate.resolve(
      jsonResponse(
        { detail: { code: 'unauthorized', error: 'old session expired' } },
        { status: 401 },
      ),
    )
    let stale401Err: unknown
    try {
      await slow401Req
    } catch (err) {
      stale401Err = err
    }
    expect(isAbortError(stale401Err)).toBe(true)
    expect(runtime.auth.getSession().phase).toBe('authenticated')
    expect(runtime.auth.getSession().authenticated).toBe(true)
    expect(runtime.auth.getSession().sessionEpoch).toBe(newSessionEpoch)
    expect(redirectHandler).toHaveBeenCalledTimes(1)
  })

  it('handles completeSetup: structured payloads, 409 conflicts (3 kinds), 400 env_managed_conflict, timeout/503 outcomeUnknown with 0 retries, and success without auto-login', async () => {
    const needsSetupResponse = () =>
      jsonResponse({
        installed: false,
        needs_setup: true,
        database: {
          backend: 'postgres',
          backend_managed_by_env: false,
          dsn_managed_by_env: false,
          supported_backends: ['sqlite', 'mysql', 'postgres'],
        },
      })

    // 1. 409 already_installed -> 主动重检刷新为 unauthenticated
    {
      let installed = false
      const auth = createRealAuthService(createQueryClient(), {
        apiBase: '',
        fetchImpl: vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
          const url = String(input)
          if (url === '/auth/setup' && init?.method === 'GET') {
            return installed
              ? jsonResponse({ installed: true, needs_setup: false })
              : needsSetupResponse()
          }
          if (url === '/auth/status') {
            return jsonResponse({ ok: false, authenticated: false })
          }
          installed = true
          return jsonResponse(
            { detail: { code: 'already_installed', error: '已安装' } },
            { status: 409 },
          )
        }),
      })
      await auth.initialize()
      await expect(
        auth.completeSetup!({
          adminPassword: '  Password123  ',
          confirmPassword: '  Password123  ',
          database: { backend: 'sqlite' },
        }),
      ).rejects.toMatchObject({
        status: 409,
        code: 'already_installed',
        outcomeUnknown: false,
      })
      expect(auth.getSession().phase).toBe('unauthenticated')
      expect(auth.getSession().setup.state).toBe('installed')
    }

    // 2. 409 setup_interrupted -> 锁定为 setup_interrupted，后续提交直接拒绝且 0 次 POST
    {
      let postCount = 0
      let interrupted = false
      const auth = createRealAuthService(createQueryClient(), {
        apiBase: '',
        fetchImpl: vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
          const url = String(input)
          if (url === '/auth/setup' && init?.method === 'GET') {
            return interrupted
              ? jsonResponse({
                  installed: false,
                  needs_setup: false,
                  interrupted: true,
                })
              : needsSetupResponse()
          }
          postCount += 1
          interrupted = true
          return jsonResponse(
            { detail: { code: 'setup_interrupted', error: '中断' } },
            { status: 409 },
          )
        }),
      })
      await auth.initialize()
      await expect(
        auth.completeSetup!({
          adminPassword: 'Password123',
          confirmPassword: 'Password123',
          database: { backend: 'sqlite' },
        }),
      ).rejects.toMatchObject({
        status: 409,
        code: 'setup_interrupted',
      })
      expect(auth.getSession().phase).toBe('setup_interrupted')

      // 锁定后再次提交直接报错，不发 POST
      await expect(
        auth.completeSetup!({
          adminPassword: 'Password123',
          confirmPassword: 'Password123',
        }),
      ).rejects.toMatchObject({
        status: 409,
        code: 'setup_interrupted',
      })
      expect(postCount).toBe(1)
    }

    // 3. 409 setup_in_progress 保留 setup_required，400 env_managed_conflict 分类 validation
    {
      let postCount = 0
      const auth = createRealAuthService(createQueryClient(), {
        apiBase: '',
        fetchImpl: vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
          const url = String(input)
          if (url === '/auth/setup' && init?.method === 'GET') {
            return needsSetupResponse()
          }
          postCount += 1
          if (postCount === 1) {
            return jsonResponse(
              { detail: { code: 'setup_in_progress', error: '安装进行中' } },
              { status: 409 },
            )
          }
          return jsonResponse(
            { detail: { code: 'env_managed_conflict', error: '环境变量接管冲突' } },
            { status: 400 },
          )
        }),
      })
      await auth.initialize()

      await expect(
        auth.completeSetup!({
          adminPassword: 'Password123',
          confirmPassword: 'Password123',
          database: { backend: 'sqlite' },
        }),
      ).rejects.toMatchObject({
        status: 409,
        code: 'setup_in_progress',
        outcomeUnknown: false,
      })
      expect(auth.getSession().phase).toBe('setup_required')

      await expect(
        auth.completeSetup!({
          adminPassword: 'Password123',
          confirmPassword: 'Password123',
          database: {
            backend: 'postgres',
            host: '127.0.0.1',
            port: 5432,
            database: 'jm',
            username: 'u',
            password: 'p',
            tlsMode: 'require',
          },
        }),
      ).rejects.toMatchObject({
        status: 400,
        kind: 'validation',
        code: 'env_managed_conflict',
        outcomeUnknown: false,
      })
    }

    // 4. 503 setup_timeout / runtime_activation_failed / 超时 -> outcomeUnknown=true 且零自动重放
    for (const mode of [
      'timeout',
      'setup_timeout',
      'runtime_activation_failed',
      'server_shutting_down',
    ] as const) {
      let postCount = 0
      const auth = createRealAuthService(createQueryClient(), {
        apiBase: '',
        writeTimeoutMs: 15,
        fetchImpl: vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
          const url = String(input)
          if (url === '/auth/setup' && init?.method === 'GET') {
            return Promise.resolve(needsSetupResponse())
          }
          postCount += 1
          if (mode === 'timeout') {
            return new Promise<Response>((_res, rej) => {
              init?.signal?.addEventListener(
                'abort',
                () => rej(new DOMException('timeout', 'AbortError')),
                { once: true },
              )
            })
          }
          return Promise.resolve(
            jsonResponse(
              { detail: { code: mode, error: mode } },
              { status: 503 },
            ),
          )
        }),
      })
      await auth.initialize()
      await expect(
        auth.completeSetup!({
          adminPassword: 'Password123',
          confirmPassword: 'Password123',
          database: { backend: 'sqlite' },
        }),
      ).rejects.toMatchObject({
        outcomeUnknown: true,
      })
      expect(postCount, mode).toBe(1)
    }

    // 5. 成功提交：验证结构化载荷且成功后绝不自动登录
    {
      let installed = false
      let capturedBody: Record<string, unknown> | null = null
      const auth = createRealAuthService(createQueryClient(), {
        apiBase: '',
        fetchImpl: vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
          const url = String(input)
          if (url === '/auth/setup' && init?.method === 'GET') {
            return installed
              ? jsonResponse({ installed: true, needs_setup: false })
              : needsSetupResponse()
          }
          if (url === '/auth/setup' && init?.method === 'POST') {
            capturedBody = JSON.parse(String(init.body)) as Record<string, unknown>
            installed = true
            return jsonResponse({
              ok: true,
              installed: true,
              needs_setup: false,
            })
          }
          if (url === '/auth/status') {
            return jsonResponse({ ok: false, authenticated: false })
          }
          throw new Error(`unexpected ${url}`)
        }),
      })

      await auth.initialize()
      const afterSetup = await auth.completeSetup!({
        adminPassword: '  AdminPass#2026  ',
        confirmPassword: '  AdminPass#2026  ',
        database: {
          backend: 'postgres',
          host: 'db.internal',
          port: 5432,
          database: 'jovemage',
          username: 'jm_user',
          password: 'db_secret_password',
          tlsMode: 'require',
        },
      })

      expect(capturedBody).toEqual({
        admin_password: '  AdminPass#2026  ',
        confirm_password: '  AdminPass#2026  ',
        database: {
          backend: 'postgres',
          host: 'db.internal',
          port: 5432,
          database: 'jovemage',
          username: 'jm_user',
          password: 'db_secret_password',
          tls_mode: 'require',
        },
      })
      expect(afterSetup.phase).toBe('unauthenticated')
      expect(afterSetup.authenticated).toBe(false)
      expect(afterSetup.setup.state).toBe('installed')
    }

    // 6. SQLite 剥离外库字段、环境接管 DSN 省略 database
    {
      const capturedBodies: Array<Record<string, unknown>> = []
      const auth = createRealAuthService(createQueryClient(), {
        apiBase: '',
        fetchImpl: vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
          const url = String(input)
          if (url === '/auth/setup' && init?.method === 'GET') {
            return jsonResponse({
              installed: false,
              needs_setup: true,
              database: {
                backend: 'sqlite',
                backend_managed_by_env: true,
                dsn_managed_by_env: false,
                supported_backends: ['sqlite'],
              },
            })
          }
          if (url === '/auth/setup' && init?.method === 'POST') {
            capturedBodies.push(
              JSON.parse(String(init.body)) as Record<string, unknown>,
            )
            return jsonResponse(
              { detail: { code: 'setup_in_progress', error: '进行中' } },
              { status: 409 },
            )
          }
          throw new Error(`unexpected ${url}`)
        }),
      })

      await auth.initialize()
      await expect(
        auth.completeSetup!({
          adminPassword: 'Password123',
          confirmPassword: 'Password123',
          database: {
            backend: 'sqlite',
            host: 'should-be-dropped',
            port: 3306,
          },
        }),
      ).rejects.toBeInstanceOf(ConsoleServiceError)

      await expect(
        auth.completeSetup!({
          adminPassword: 'Password123',
          confirmPassword: 'Password123',
        }),
      ).rejects.toBeInstanceOf(ConsoleServiceError)

      expect(capturedBodies[0]).toEqual({
        admin_password: 'Password123',
        confirm_password: 'Password123',
        database: { backend: 'sqlite' },
      })
      expect(capturedBodies[1]).toEqual({
        admin_password: 'Password123',
        confirm_password: 'Password123',
      })
    }
  })

  it('serializes cookie-mutating operations (login/logout) without overlapping requests', async () => {
    const qc = createQueryClient()
    const loginGate = deferred<Response>()
    const events: string[] = []

    const auth = createRealAuthService(qc, {
      apiBase: '',
      fetchImpl: vi.fn((input: RequestInfo | URL) => {
        const url = String(input)
        events.push(`start:${url}`)
        if (url === '/auth/login') {
          return loginGate.promise
        }
        if (url === '/auth/logout') {
          return Promise.resolve(jsonResponse({ ok: true }))
        }
        return Promise.reject(new Error(`unexpected ${url}`))
      }),
    })

    const loginPromise = auth.login('pwd')
    const logoutPromise = auth.logout()
    await flushMicrotasks()

    // login 未完成前，logout 绝不提前发出
    expect(events).toEqual(['start:/auth/login'])

    loginGate.resolve(
      jsonResponse({
        ok: true,
        authenticated: true,
        csrf_token: 'csrf-serial',
        version: '1.0.0',
      }),
    )
    await loginPromise
    const logoutResult = await logoutPromise
    expect(logoutResult.status).toBe('logged_out')
    expect(events).toEqual(['start:/auth/login', 'start:/auth/logout'])
  })

  it('strips external database fields when dsnManagedByEnv=true, rolls back checking on force-probe abort, and locks session_uncertain on malformed logout 200', async () => {
    // 1. dsnManagedByEnv=true 时即使调用方误传外库字段也彻底剥离 database 覆盖键
    const qc1 = createQueryClient()
    let postedSetupBody: Record<string, unknown> | null = null
    let installedFlag = false
    const auth1 = createRealAuthService(qc1, {
      apiBase: '',
      fetchImpl: vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input)
        const method = (init?.method ?? 'GET').toUpperCase()
        if (url === '/auth/setup' && method === 'GET') {
          if (installedFlag) {
            return Promise.resolve(
              jsonResponse({ installed: true, needs_setup: false }),
            )
          }
          return Promise.resolve(
            jsonResponse({
              installed: false,
              needs_setup: true,
              database: {
                backend: 'postgres',
                backend_managed_by_env: true,
                dsn_managed_by_env: true,
                supported_backends: ['sqlite', 'mysql', 'postgres'],
              },
            }),
          )
        }
        if (url === '/auth/setup' && method === 'POST') {
          postedSetupBody = JSON.parse(String(init?.body ?? '{}')) as Record<
            string,
            unknown
          >
          installedFlag = true
          return Promise.resolve(
            jsonResponse({ ok: true, installed: true, needs_setup: false }),
          )
        }
        if (url === '/auth/status') {
          return Promise.resolve(
            jsonResponse({ ok: false, authenticated: false }),
          )
        }
        return Promise.reject(new Error(`unexpected ${url}`))
      }),
    })
    await auth1.initialize()
    await auth1.completeSetup!({
      adminPassword: 'Password123',
      confirmPassword: 'Password123',
      database: {
        backend: 'postgres',
        host: 'override.invalid',
        port: 5432,
        database: 'evil',
      },
    })
    expect(postedSetupBody).toEqual({
      admin_password: 'Password123',
      confirm_password: 'Password123',
    })

    // 2. 从 error 态发起 force initialize 并中途 abort 时，phase 回滚回 error 不永久锁死在 checking
    const qc2 = createQueryClient()
    let probeAttempt = 0
    const auth2 = createRealAuthService(qc2, {
      apiBase: '',
      fetchImpl: vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
        probeAttempt += 1
        if (probeAttempt === 1) {
          return Promise.resolve(
            jsonResponse({ detail: { code: 'maintenance_mode' } }, { status: 503 }),
          )
        }
        if (probeAttempt === 2) {
          return new Promise<Response>((_res, rej) => {
            init?.signal?.addEventListener('abort', () =>
              rej(new DOMException('Aborted', 'AbortError')),
            )
          })
        }
        return Promise.resolve(
          jsonResponse({ installed: true, needs_setup: false }),
        )
      }),
    })
    const failedBoot = await auth2.initialize()
    expect(failedBoot.phase).toBe('error')

    const ac = new AbortController()
    const abortedRetry = auth2.initialize({ force: true, signal: ac.signal })
    ac.abort()
    await expect(abortedRetry).rejects.toThrow()
    expect(auth2.getSession().phase).toBe('error')
    expect(auth2.getSession().bootError).not.toBeNull()

    // 3. logout 返回 HTTP 200 但响应体畸形时保守切入 session_uncertain
    const qc3 = createQueryClient()
    const auth3 = createRealAuthService(qc3, {
      apiBase: '',
      fetchImpl: vi.fn((input: RequestInfo | URL) => {
        const url = String(input)
        if (url === '/auth/login') {
          return Promise.resolve(
            jsonResponse({
              ok: true,
              authenticated: true,
              csrf_token: 'csrf-malformed-test',
              version: '1.0.0',
            }),
          )
        }
        if (url === '/auth/logout') {
          return Promise.resolve(jsonResponse({ unexpected: true }, { status: 200 }))
        }
        return Promise.reject(new Error(`unexpected ${url}`))
      }),
    })
    await auth3.login('pwd')
    const malformedLogout = await auth3.logout()
    expect(malformedLogout.status).toBe('unknown')
    expect(auth3.getSession().phase).toBe('session_uncertain')
    expect(auth3.getSession().authenticated).toBe(false)
  })

  it('protectedRequest / protectedPost / protectedDelete 仅在闭包内注入 CSRF、未认证拦截且会话切换后丢弃迟到响应', async () => {
    const qc = createQueryClient()
    const captured: Array<{
      method: string
      url: string
      csrf: string | null
    }> = []
    let writeGate = deferred<Response>()
    let loginCount = 0

    const runtime = createRealAuthRuntime(qc, {
      apiBase: '',
      fetchImpl: vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input)
        const method = (init?.method ?? 'GET').toUpperCase()
        const headers = new Headers(init?.headers)
        captured.push({ method, url, csrf: headers.get('X-CSRF-Token') })

        if (url === '/auth/login') {
          loginCount += 1
          return Promise.resolve(
            jsonResponse({
              ok: true,
              authenticated: true,
              csrf_token: `private-csrf-secret-${loginCount}`,
              version: '1.0.0',
            }),
          )
        }
        if (url === '/auth/logout') {
          return Promise.resolve(jsonResponse({ ok: true }))
        }
        if (url === '/api/accounts/update' && method === 'POST') {
          return writeGate.promise
        }
        return Promise.resolve(jsonResponse({ ok: true }))
      }),
    })

    // 1. 未认证时直接拒绝，不外发任何网络请求
    await expect(
      runtime.protectedPost('/api/accounts/update', {
        body: { account_id: 'acc-1' },
      }),
    ).rejects.toMatchObject({
      kind: 'unauthorized',
      status: 401,
      code: 'unauthorized',
    })
    expect(captured).toHaveLength(0)

    // 2. 登录后写请求自动附加闭包私有 X-CSRF-Token，GET 不附带，且 CSRF 不外泄至 session
    await runtime.auth.login('admin-pass')
    expect(JSON.stringify(runtime.auth.getSession())).not.toContain(
      'private-csrf-secret',
    )

    await runtime.protectedRequest('/api/accounts/summary', { method: 'GET' })
    await runtime.protectedDelete('/api/accounts', {
      body: { account_ids: ['acc-1'], as_task: false },
    })

    const getCall = captured.find((c) => c.url === '/api/accounts/summary')
    const delCall = captured.find(
      (c) => c.url === '/api/accounts' && c.method === 'DELETE',
    )
    expect(getCall?.csrf).toBeNull()
    expect(delCall?.csrf).toBe('private-csrf-secret-1')

    // 3. 在途写请求遭遇会话切换（退出重登）后丢弃迟到结果并抛出 AbortError，且不自动重放
    writeGate = deferred<Response>()
    const pendingWrite = runtime.protectedPost('/api/accounts/update', {
      body: { account_id: 'acc-1', status: '禁用' },
    })
    await flushMicrotasks()

    await runtime.auth.logout()
    await runtime.auth.login('admin-pass')
    writeGate.resolve(jsonResponse({ ok: true }))

    let caught: unknown
    try {
      await pendingWrite
    } catch (err) {
      caught = err
    }
    expect(isAbortError(caught)).toBe(true)
    expect(
      captured.filter((c) => c.url === '/api/accounts/update'),
    ).toHaveLength(1)
  })

  it('F4 会话切代联动清理：同步绑定 opsHandoff 代次读取器，在退出、401 与改密重登时立即清空交接与全部私图 Blob URL', async () => {
    const origCreateObjectURL = URL.createObjectURL
    const origRevokeObjectURL = URL.revokeObjectURL
    let blobSeq = 0
    const revokedUrls: string[] = []
    URL.createObjectURL = vi.fn(() => {
      blobSeq += 1
      return `blob:http://localhost/auth-cleanup-${blobSeq}`
    })
    URL.revokeObjectURL = vi.fn((url: string) => {
      revokedUrls.push(url)
    })

    try {
      clearOpsHandoff()
      revokeAllActivePrivateMediaUrls()

      let media401 = false
      const qc = createQueryClient()
      const runtime = createRealAuthRuntime(qc, {
        apiBase: '/jovemage',
        fetchImpl: vi.fn(async (input: RequestInfo | URL) => {
          const url = String(input)
          if (url === '/jovemage/auth/login') {
            return jsonResponse({
              ok: true,
              authenticated: true,
              csrf_token: 'csrf-f4-cleanup',
              version: '1.0.0',
            })
          }
          if (url === '/jovemage/auth/logout') {
            return jsonResponse({ ok: true })
          }
          if (url === '/jovemage/api/auth/password') {
            return jsonResponse({ ok: true })
          }
          if (url.startsWith('/jovemage/images/')) {
            if (media401) {
              return jsonResponse(
                { detail: { code: 'unauthorized', error: 'expired' } },
                { status: 401 },
              )
            }
            return new Response(new Uint8Array([0x89, 0x50, 0x4e, 0x47]), {
              status: 200,
              headers: { 'Content-Type': 'image/png' },
            })
          }
          return jsonResponse({ ok: true })
        }),
      })

      // 1. 未认证时 protectedMediaFetch 零请求拒绝
      await expect(
        runtime.protectedMediaFetch('/images/2026/a.png'),
      ).rejects.toMatchObject({ kind: 'unauthorized', status: 401 })

      // 2. 登录后写入 opsHandoff 与私图 Blob，验证代次一致可消费，随后 logout 立即双清
      await runtime.auth.login('admin-pass')
      expect(
        setOpsHandoff({ kind: 'gallery_task', taskId: 'task-epoch-01', imageIndex: 0 }),
      ).toBe(true)
      expect(peekOpsHandoffTargetPath()).toBe('/gallery')

      const img1 = await runtime.protectedMediaFetch('/images/2026/a.png')
      expect(getActivePrivateMediaUrlCount()).toBe(1)

      await runtime.auth.logout()
      expect(peekOpsHandoffTargetPath()).toBeNull()
      expect(consumeOpsHandoff('gallery_task')).toBeNull()
      expect(getActivePrivateMediaUrlCount()).toBe(0)
      expect(revokedUrls).toContain(img1.objectUrl)

      // 3. 重新登录后通过 protectedMediaFetch 遭遇 401：立即触发失效并清理交接与已存 Blob URL
      await runtime.auth.login('admin-pass')
      const onRedirect = vi.fn()
      runtime.auth.setUnauthorizedRedirectHandler?.(onRedirect)

      const img2 = await runtime.protectedMediaFetch('/images/2026/b.png')
      expect(
        setOpsHandoff({ kind: 'pending_task', taskId: 'task-pending-401' }),
      ).toBe(true)
      expect(getActivePrivateMediaUrlCount()).toBe(1)

      media401 = true
      await expect(
        runtime.protectedMediaFetch('/images/2026/c.png'),
      ).rejects.toMatchObject({ kind: 'unauthorized', status: 401 })

      expect(onRedirect).toHaveBeenCalledTimes(1)
      expect(runtime.auth.getSession().phase).toBe('unauthenticated')
      expect(peekOpsHandoffTargetPath()).toBeNull()
      expect(getActivePrivateMediaUrlCount()).toBe(0)
      expect(revokedUrls).toContain(img2.objectUrl)

      // 4. 改密成功同样推进代次并清理交接与 Blob URL
      media401 = false
      await runtime.auth.login('admin-pass')
      const img3 = await runtime.protectedMediaFetch('/images/2026/d.png')
      expect(
        setOpsHandoff({ kind: 'gallery_task', taskId: 'task-pwd-change' }),
      ).toBe(true)

      await runtime.auth.changePassword?.({
        currentPassword: 'old-password',
        newPassword: 'new-strong-password',
      })
      expect(peekOpsHandoffTargetPath()).toBeNull()
      expect(getActivePrivateMediaUrlCount()).toBe(0)
      expect(revokedUrls).toContain(img3.objectUrl)
    } finally {
      clearOpsHandoff()
      revokeAllActivePrivateMediaUrls()
      URL.createObjectURL = origCreateObjectURL
      URL.revokeObjectURL = origRevokeObjectURL
    }
  })
})

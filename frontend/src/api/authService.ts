import type { QueryClient } from '@tanstack/react-query'
import {
  ConsoleServiceError,
  type AuthSession,
  type BackupDownloadResult,
  type ChangePasswordInput,
  type ConsoleAuthService,
  type FetchPrivateMediaOptions,
  type LogoutResult,
  type PrivateMediaBlobResult,
  type SetupSubmitInput,
} from '@/contracts/console'
import { buildAdminApiUrl } from '@/lib/runtimePaths'
import {
  clearAllConsoleHandoffsAndReturnState,
  setConsoleHandoffSessionEpochReader,
} from '@/lib/consoleHandoff'
import {
  clearOpsHandoff,
  setOpsHandoffSessionEpochReader,
} from '@/lib/opsHandoff'
import {
  createAbortError,
  createAdminHttpClient,
  isAbortError,
  toConsoleErrorInfo,
  type AdminHttpClient,
  type AdminHttpClientOptions,
  type AdminHttpResponse,
  type AdminRequestOptions,
} from './http'
import {
  createPrivateMediaClient,
  revokeAllActivePrivateMediaUrls,
} from './mediaBinary'
import {
  parseApiErrorEnvelope,
  parseAuthStatusResponse,
  parseLoginResponse,
  parseOkResponse,
  parseSetupStatusResponse,
  parseSetupSubmitResponse,
} from './schemas'

const SETUP_OUTCOME_UNKNOWN_CODES = new Set<string>([
  'setup_timeout',
  'runtime_activation_failed',
  'server_shutting_down',
])

const LOGOUT_UNCERTAIN_REASON =
  '退出请求结果未知，服务器可能已撤销会话，请重新核查会话状态。'
const PASSWORD_CHANGE_UNCERTAIN_REASON =
  '修改密码请求结果未知，可能已生效并撤销会话，请重新核查会话状态。'
const PASSWORD_CHANGED_NOTICE =
  '管理员密码已更新，请使用新密码重新登录。'
const SESSION_EXPIRED_NOTICE =
  '管理员会话已过期，请重新登录。'

export type RealAuthServiceOptions = Omit<
  AdminHttpClientOptions,
  'getSessionEpoch' | 'onUnauthorized'
>

export interface RealAuthRuntime {
  readonly auth: ConsoleAuthService
  readonly http: AdminHttpClient
  getSessionEpoch: () => number
  handleProtectedUnauthorized: (requestEpoch: number) => void
  /**
   * 供真实只读数据源共享的受保护 GET 执行器：
   * 自动注入请求代次 epoch，401 统一合流至 handleProtectedUnauthorized，
   * 并在响应（含失败）返回后核对代次，若会话已切换则丢弃迟到响应并抛出 AbortError。
   */
  protectedGet: <T = unknown>(
    path: string,
    options?: Omit<
      AdminRequestOptions,
      'method' | 'body' | 'csrfToken' | 'sessionEpoch'
    >,
  ) => Promise<AdminHttpResponse<T>>
  /**
   * 供真实数据源共享的受保护通用/写请求执行器：
   * - 发起前强制核对 authenticated 态（未认证直接拒绝，不外发）；
   * - 仅在闭包内部为写方法（POST/PUT/PATCH/DELETE）注入私有 csrfToken（绝不外泄）；
   * - 严禁自动重试或重放写请求；
   * - 401 统一合流至 handleProtectedUnauthorized，并在返回后核对 sessionEpoch 隔离迟到响应。
   */
  protectedRequest: <T = unknown>(
    path: string,
    options?: Omit<AdminRequestOptions, 'csrfToken' | 'sessionEpoch'>,
  ) => Promise<AdminHttpResponse<T>>
  protectedPost: <T = unknown>(
    path: string,
    options?: Omit<
      AdminRequestOptions,
      'method' | 'csrfToken' | 'sessionEpoch'
    >,
  ) => Promise<AdminHttpResponse<T>>
  protectedDelete: <T = unknown>(
    path: string,
    options?: Omit<
      AdminRequestOptions,
      'method' | 'csrfToken' | 'sessionEpoch'
    >,
  ) => Promise<AdminHttpResponse<T>>
  /**
   * 供真实数据源共享的受控同源私有媒体二进制读取器：
   * 复用同源 apiBase、sessionEpoch、fetchImpl 与 401 失效钩子，
   * 强制校验路径、禁止重定向并验光栅图 MIME，切代自动回收全部 Blob URL。
   */
  protectedMediaFetch: (
    rawUrl: string,
    options?: FetchPrivateMediaOptions,
  ) => Promise<PrivateMediaBlobResult>
  /**
   * 供真实数据源共享的受保护备份归档流式下载器（GET /api/backups/:id/download）：
   * - 强校验同源 Cookie 会话与安全文件名，固定 cache: 'no-store'、redirect: 'manual'；
   * - 严格区分二进制归档流与 JSON/HTML 错误响应，绝不把报错 JSON 保存成 .zip 文件；
   * - 401 合流 handleProtectedUnauthorized，响应完成后复核 sessionEpoch 隔离迟到响应。
   */
  protectedBackupDownload: (
    idOrFileName: string,
    signal?: AbortSignal,
  ) => Promise<BackupDownloadResult>
}

function waitWithSignal<T>(
  promise: Promise<T>,
  signal?: AbortSignal,
): Promise<T> {
  if (!signal) return promise
  if (signal.aborted) {
    return Promise.reject(createAbortError())
  }
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => {
      reject(createAbortError())
    }
    signal.addEventListener('abort', onAbort, { once: true })
    promise.then(
      (value) => {
        signal.removeEventListener('abort', onAbort)
        resolve(value)
      },
      (err) => {
        signal.removeEventListener('abort', onAbort)
        reject(err)
      },
    )
  })
}

function buildSetupSubmitPayload(
  input: SetupSubmitInput,
  setupDb: AuthSession['setup']['database'],
): Record<string, unknown> {
  const payload: Record<string, unknown> = {
    // 密码保持原值提交，绝不 trim，与 Go 端原值比对及 UTF-8 字节计数一致
    admin_password: input.adminPassword,
    confirm_password: input.confirmPassword,
  }

  const dsnManagedByEnv = setupDb?.dsnManagedByEnv === true
  const backendManagedByEnv = setupDb?.backendManagedByEnv === true

  // 环境变量接管 DSN 时禁止向服务端提交任何 database 覆盖字段
  if (dsnManagedByEnv || !input.database) {
    return payload
  }

  const db = input.database
  const effectiveBackend =
    backendManagedByEnv && setupDb ? setupDb.backend : db.backend
  if (effectiveBackend === 'sqlite') {
    payload.database = { backend: 'sqlite' }
    return payload
  }

  const dbPayload: Record<string, unknown> = {
    backend: effectiveBackend,
  }
  if (db.host !== undefined) dbPayload.host = db.host
  if (db.port !== undefined && Number.isFinite(db.port)) {
    dbPayload.port = Math.trunc(db.port)
  }
  if (db.database !== undefined) dbPayload.database = db.database
  if (db.username !== undefined) dbPayload.username = db.username
  if (db.password !== undefined) dbPayload.password = db.password
  if (db.tlsMode !== undefined) dbPayload.tls_mode = db.tlsMode

  payload.database = dbPayload
  return payload
}

/**
 * 创建真实管理端会话运行时（auth 服务 + 同源受保护 HTTP 执行器）。
 *
 * 安全不变量：
 * 1. CSRF 令牌仅驻留本函数闭包私有变量，绝不写入存储、QueryClient 或 AuthSession；
 * 2. 所有身份切换严格先推进态与单调 sessionEpoch、取消并清空 QueryClient，再通知订阅者；
 * 3. 登录、退出、改密、首次安装经串行互斥队列执行，绝不自动重放写请求；
 * 4. 所有异步写回前核对 epoch 与请求序号，彻底隔离并发与迟到响应。
 */
export function createRealAuthRuntime(
  queryClient: QueryClient,
  options?: RealAuthServiceOptions,
): RealAuthRuntime {
  let csrfToken = ''
  let sessionEpoch = 1
  let initSeq = 0

  // 同步注册内存跨页交接会话代次读取器，确保跨页一次性交接与当前管理员会话代次严格绑定
  setOpsHandoffSessionEpochReader(() => sessionEpoch)
  setConsoleHandoffSessionEpochReader(() => sessionEpoch)
  let unauthorizedHandledEpoch = 0
  let isPasswordChangeInFlight = false
  let deferredUnauthorizedEpoch: number | null = null
  let unauthorizedRedirectHandler: (() => void) | null = null

  let inflightInitPromise: Promise<AuthSession> | null = null
  let inflightInitEpoch = 0

  // 变更 Cookie 的写操作串行互斥队列
  let authMutationTail: Promise<void> = Promise.resolve()

  const listeners = new Set<() => void>()

  let session: AuthSession = {
    phase: 'idle',
    authenticated: false,
    sessionEpoch,
    displayName: '管理员',
    version: null,
    setup: {
      state: 'unknown',
      database: null,
    },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
  }

  function notify(): void {
    for (const listener of Array.from(listeners)) {
      listener()
    }
  }

  function commitSession(next: AuthSession): AuthSession {
    session = next
    notify()
    return session
  }

  function enqueueAuthMutation<T>(task: () => Promise<T>): Promise<T> {
    const previous = authMutationTail
    let release!: () => void
    authMutationTail = new Promise<void>((resolve) => {
      release = resolve
    })
    return previous.then(async () => {
      try {
        return await task()
      } finally {
        release()
      }
    })
  }

  function transitionEpochAndClearCache(
    nextCsrf: string,
    buildNextSession: (nextEpoch: number) => AuthSession,
  ): AuthSession {
    sessionEpoch += 1
    initSeq += 1
    inflightInitPromise = null
    inflightInitEpoch = 0
    csrfToken = nextCsrf
    session = buildNextSession(sessionEpoch)
    clearOpsHandoff()
    clearAllConsoleHandoffsAndReturnState()
    revokeAllActivePrivateMediaUrls()
    void queryClient.cancelQueries()
    queryClient.clear()
    notify()
    return session
  }

  function handleProtectedUnauthorized(requestEpoch: number): void {
    // 旧代次迟到 401 绝不踢掉新会话
    if (requestEpoch !== sessionEpoch) {
      return
    }
    // 改密在途期间暂缓其他请求触发的 401 跳转
    if (isPasswordChangeInFlight) {
      deferredUnauthorizedEpoch = requestEpoch
      return
    }
    if (session.phase !== 'authenticated') {
      return
    }
    // 同代次去重：每代次只触发一次清理与跳转回调
    if (unauthorizedHandledEpoch === requestEpoch) {
      return
    }
    unauthorizedHandledEpoch = requestEpoch

    transitionEpochAndClearCache('', (nextEpoch) => ({
      ...session,
      phase: 'unauthenticated',
      authenticated: false,
      sessionEpoch: nextEpoch,
      version: null,
      bootError: null,
      uncertainReason: null,
      sessionNotice: SESSION_EXPIRED_NOTICE,
    }))

    unauthorizedRedirectHandler?.()
  }

  const http = createAdminHttpClient({
    ...options,
    getSessionEpoch: () => sessionEpoch,
    onUnauthorized: handleProtectedUnauthorized,
  })

  const privateMedia = createPrivateMediaClient({
    apiBase: http.apiBase,
    currentOrigin: options?.currentOrigin,
    fetchImpl: options?.fetchImpl,
    readTimeoutMs: options?.readTimeoutMs,
    getSessionEpoch: () => sessionEpoch,
    isAuthenticated: () =>
      session.phase === 'authenticated' && session.authenticated,
    onUnauthorized: handleProtectedUnauthorized,
  })

  async function verifySessionAfterDeferredUnauthorized(
    expectedEpoch: number,
  ): Promise<void> {
    if (expectedEpoch !== sessionEpoch || session.phase !== 'authenticated') {
      return
    }
    try {
      const res = await http.get('/auth/status', {
        sessionEpoch: expectedEpoch,
        skipUnauthorizedHook: true,
      })
      if (expectedEpoch !== sessionEpoch || session.phase !== 'authenticated') {
        return
      }
      const parsed = parseAuthStatusResponse(res.data)
      if (!parsed.authenticated) {
        handleProtectedUnauthorized(expectedEpoch)
        return
      }
      csrfToken = parsed.csrfToken
      if (session.version !== parsed.version) {
        commitSession({
          ...session,
          version: parsed.version,
        })
      }
    } catch (err) {
      if (expectedEpoch !== sessionEpoch || session.phase !== 'authenticated') {
        return
      }
      if (
        err instanceof ConsoleServiceError &&
        err.status === 503 &&
        err.code === 'setup_required'
      ) {
        void runProbe({ force: true })
      }
    }
  }

  async function executeSetupAndStatusProbe(
    startEpoch: number,
    seq: number,
    signal?: AbortSignal,
    allowStatus503Retry = true,
  ): Promise<AuthSession> {
    const isStale = () => sessionEpoch !== startEpoch || initSeq !== seq

    // 第一步：先查 GET /auth/setup
    let setupRaw: unknown
    try {
      const setupRes = await http.get('/auth/setup', {
        signal,
        sessionEpoch: startEpoch,
        skipUnauthorizedHook: true,
      })
      setupRaw = setupRes.data
    } catch (err) {
      if (isAbortError(err)) {
        throw err
      }
      if (isStale()) return session
      csrfToken = ''
      return commitSession({
        ...session,
        phase: 'error',
        authenticated: false,
        sessionEpoch,
        version: null,
        setup: { state: 'error', database: null },
        bootError: toConsoleErrorInfo(err),
        uncertainReason: null,
      })
    }

    if (isStale()) return session

    let setupDto: ReturnType<typeof parseSetupStatusResponse>
    try {
      setupDto = parseSetupStatusResponse(setupRaw)
    } catch {
      if (isStale()) return session
      csrfToken = ''
      return commitSession({
        ...session,
        phase: 'error',
        authenticated: false,
        sessionEpoch,
        version: null,
        setup: { state: 'error', database: null },
        bootError: {
          kind: 'server_error',
          code: 'invalid_setup_response',
          message: '实例安装状态响应结构异常，请稍后重试或检查服务状态。',
          outcomeUnknown: false,
        },
        uncertainReason: null,
      })
    }

    if (setupDto.state === 'interrupted') {
      if (isStale()) return session
      csrfToken = ''
      return commitSession({
        ...session,
        phase: 'setup_interrupted',
        authenticated: false,
        sessionEpoch,
        version: null,
        setup: { state: 'interrupted', database: null },
        bootError: null,
        uncertainReason: null,
      })
    }

    if (setupDto.state === 'needs_setup') {
      if (isStale()) return session
      csrfToken = ''
      return commitSession({
        ...session,
        phase: 'setup_required',
        authenticated: false,
        sessionEpoch,
        version: null,
        setup: {
          state: 'needs_setup',
          database: setupDto.database,
        },
        bootError: null,
        uncertainReason: null,
      })
    }

    // 第二步：仅在 installed 时查询 GET /auth/status
    let statusRaw: unknown
    try {
      const statusRes = await http.get('/auth/status', {
        signal,
        sessionEpoch: startEpoch,
        skipUnauthorizedHook: true,
      })
      statusRaw = statusRes.data
    } catch (err) {
      if (isAbortError(err)) {
        throw err
      }
      if (isStale()) return session

      // 仅 HTTP 503 且 code === 'setup_required' 回检一次 GET /auth/setup；
      // 维护模式或其他 503 绝不误跳首次安装！
      if (
        allowStatus503Retry &&
        err instanceof ConsoleServiceError &&
        err.status === 503 &&
        err.code === 'setup_required'
      ) {
        return executeSetupAndStatusProbe(startEpoch, seq, signal, false)
      }

      csrfToken = ''
      return commitSession({
        ...session,
        phase: 'error',
        authenticated: false,
        sessionEpoch,
        version: null,
        setup: { state: 'installed', database: null },
        bootError: toConsoleErrorInfo(err),
        uncertainReason: null,
      })
    }

    if (isStale()) return session

    let statusDto: ReturnType<typeof parseAuthStatusResponse>
    try {
      statusDto = parseAuthStatusResponse(statusRaw)
    } catch {
      if (isStale()) return session
      csrfToken = ''
      return commitSession({
        ...session,
        phase: 'error',
        authenticated: false,
        sessionEpoch,
        version: null,
        setup: { state: 'installed', database: null },
        bootError: {
          kind: 'server_error',
          code: 'invalid_auth_status',
          message: '会话状态响应缺少必要安全字段，已拒绝放行，请稍后重试。',
          outcomeUnknown: false,
        },
        uncertainReason: null,
      })
    }

    if (statusDto.authenticated) {
      if (isStale()) return session
      csrfToken = statusDto.csrfToken
      return commitSession({
        ...session,
        phase: 'authenticated',
        authenticated: true,
        sessionEpoch,
        version: statusDto.version,
        setup: { state: 'installed', database: null },
        bootError: null,
        uncertainReason: null,
        sessionNotice: null,
      })
    }

    if (isStale()) return session
    csrfToken = ''
    return commitSession({
      ...session,
      phase: 'unauthenticated',
      authenticated: false,
      sessionEpoch,
      version: null,
      setup: { state: 'installed', database: null },
      bootError: null,
      uncertainReason: null,
    })
  }

  function runProbe(probeOptions?: {
    force?: boolean
    signal?: AbortSignal
  }): Promise<AuthSession> {
    const force = probeOptions?.force === true
    const signal = probeOptions?.signal

    if (signal?.aborted) {
      return Promise.reject(createAbortError())
    }

    if (!force) {
      if (inflightInitPromise && inflightInitEpoch === sessionEpoch) {
        return waitWithSignal(inflightInitPromise, signal)
      }
      if (session.phase !== 'idle') {
        return Promise.resolve(session)
      }
    }

    const startEpoch = sessionEpoch
    const seq = ++initSeq
    const prevPhase = session.phase
    const prevBootError = session.bootError
    const transitionedToChecking = prevPhase === 'idle' || prevPhase === 'error'

    if (transitionedToChecking) {
      commitSession({
        ...session,
        phase: 'checking',
        bootError: null,
      })
    }

    // 共享探测仅在 force 模式直接绑定调用方 signal；非 force 并发共享时避免单一取消误杀同批次其他等待者
    const sharedSignal = force ? signal : undefined
    const probePromise = executeSetupAndStatusProbe(
      startEpoch,
      seq,
      sharedSignal,
    )
      .catch((err) => {
        // 外部取消时回滚 checking 状态，避免永久锁死在探测加载界面
        if (
          isAbortError(err) &&
          transitionedToChecking &&
          startEpoch === sessionEpoch &&
          seq === initSeq &&
          session.phase === 'checking'
        ) {
          commitSession({
            ...session,
            phase: prevPhase,
            bootError: prevBootError,
          })
        }
        throw err
      })
      .finally(() => {
        if (inflightInitPromise === probePromise) {
          inflightInitPromise = null
          inflightInitEpoch = 0
        }
      })

    inflightInitPromise = probePromise
    inflightInitEpoch = startEpoch

    return force ? probePromise : waitWithSignal(probePromise, signal)
  }

  async function safeForceRecheck(signal?: AbortSignal): Promise<AuthSession> {
    try {
      return await runProbe({ force: true, signal })
    } catch (err) {
      if (isAbortError(err)) {
        throw err
      }
      return session
    }
  }

  const auth: ConsoleAuthService = {
    getSession: () => session,

    subscribe: (listener) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },

    initialize: (initOptions) => runProbe(initOptions),

    recheckSetup: (signal) => runProbe({ force: true, signal }),

    recheckSession: (signal) => runProbe({ force: true, signal }),

    completeSetup: (input: SetupSubmitInput, signal?: AbortSignal) =>
      enqueueAuthMutation(async () => {
        if (signal?.aborted) {
          throw createAbortError()
        }
        if (session.phase === 'setup_interrupted') {
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'setup_interrupted',
            message:
              '首次安装在中途中断并已锁定，禁止重复提交，请重启服务续办或先重检安装状态。',
            outcomeUnknown: false,
          })
        }
        if (session.phase !== 'setup_required') {
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'already_installed',
            message: '当前实例不处于待安装状态，无法提交首次安装。',
            outcomeUnknown: false,
          })
        }

        const payload = buildSetupSubmitPayload(input, session.setup.database)

        let rawRes: unknown
        try {
          // 首次安装写请求绝不自动重试
          const res = await http.post('/auth/setup', {
            body: payload,
            signal,
            skipUnauthorizedHook: true,
          })
          rawRes = res.data
        } catch (err) {
          if (isAbortError(err)) {
            throw err
          }
          if (err instanceof ConsoleServiceError) {
            if (err.status === 409 && err.code === 'already_installed') {
              await safeForceRecheck()
              throw err
            }
            if (err.status === 409 && err.code === 'setup_interrupted') {
              const latest = await safeForceRecheck()
              if (latest.phase !== 'setup_interrupted') {
                csrfToken = ''
                commitSession({
                  ...latest,
                  phase: 'setup_interrupted',
                  authenticated: false,
                  version: null,
                  setup: { state: 'interrupted', database: null },
                  bootError: null,
                  uncertainReason: null,
                })
              }
              throw err
            }
            if (err.status === 409 && err.code === 'setup_in_progress') {
              throw err
            }
            if (
              err.outcomeUnknown ||
              (err.status === 503 &&
                typeof err.code === 'string' &&
                SETUP_OUTCOME_UNKNOWN_CODES.has(err.code))
            ) {
              throw new ConsoleServiceError({
                kind: err.kind,
                status: err.status,
                code: err.code,
                message: err.message,
                retryAfterSeconds: err.retryAfterSeconds,
                outcomeUnknown: true,
              })
            }
            throw err
          }
          throw new ConsoleServiceError({
            kind: 'network_unknown',
            code: 'setup_outcome_unknown',
            message: '首次安装请求结果未知，请先重新检查安装状态，切勿重复提交。',
            outcomeUnknown: true,
          })
        }

        try {
          parseSetupSubmitResponse(rawRes)
        } catch {
          throw new ConsoleServiceError({
            kind: 'server_error',
            code: 'invalid_setup_submit_response',
            message:
              '首次安装返回了非预期响应，结果未确认，请先重新检查安装状态。',
            outcomeUnknown: true,
          })
        }

        // 安装成功后绝不签发登录会话：清空凭据、推进代次并主动只读复核状态
        transitionEpochAndClearCache('', (nextEpoch) => ({
          ...session,
          phase: 'unauthenticated',
          authenticated: false,
          sessionEpoch: nextEpoch,
          version: null,
          setup: { state: 'installed', database: null },
          bootError: null,
          uncertainReason: null,
          sessionNotice: null,
        }))

        return runProbe({ force: true, signal })
      }),

    login: (password: string, signal?: AbortSignal) =>
      enqueueAuthMutation(async () => {
        if (signal?.aborted) {
          throw createAbortError()
        }

        let rawRes: unknown
        try {
          const res = await http.post('/auth/login', {
            body: { password },
            signal,
            skipUnauthorizedHook: true,
          })
          rawRes = res.data
        } catch (err) {
          if (isAbortError(err)) {
            throw err
          }
          if (
            err instanceof ConsoleServiceError &&
            err.status === 503 &&
            err.code === 'setup_required'
          ) {
            await safeForceRecheck()
          }
          throw err
        }

        let parsed: ReturnType<typeof parseLoginResponse>
        try {
          parsed = parseLoginResponse(rawRes)
        } catch {
          throw new ConsoleServiceError({
            kind: 'server_error',
            code: 'invalid_login_response',
            message: '登录响应缺少必要安全令牌，已拒绝登录，请稍后重试。',
            outcomeUnknown: false,
          })
        }

        return transitionEpochAndClearCache(parsed.csrfToken, (nextEpoch) => ({
          ...session,
          phase: 'authenticated',
          authenticated: true,
          sessionEpoch: nextEpoch,
          version: parsed.version,
          setup: { state: 'installed', database: null },
          bootError: null,
          uncertainReason: null,
          sessionNotice: null,
        }))
      }),

    logout: () =>
      enqueueAuthMutation(async (): Promise<LogoutResult> => {
        try {
          // 退出登录绝不自动重试，且不发送 JSON 请求体
          const res = await http.post('/auth/logout', {
            csrfToken,
            skipUnauthorizedHook: true,
          })
          try {
            parseOkResponse(res.data)
          } catch {
            // HTTP 200 但响应体畸形时服务端可能已撤销会话，保守切入结果未知锁定态
            transitionEpochAndClearCache('', (nextEpoch) => ({
              ...session,
              phase: 'session_uncertain',
              authenticated: false,
              sessionEpoch: nextEpoch,
              version: null,
              bootError: null,
              uncertainReason: LOGOUT_UNCERTAIN_REASON,
              sessionNotice: null,
            }))
            return {
              status: 'unknown',
              error: {
                kind: 'network_unknown',
                status: res.status,
                code: 'invalid_logout_response',
                message: '退出登录返回了非预期响应，未能确认会话状态，请重新核查。',
                outcomeUnknown: true,
              },
            }
          }

          transitionEpochAndClearCache('', (nextEpoch) => ({
            ...session,
            phase: 'unauthenticated',
            authenticated: false,
            sessionEpoch: nextEpoch,
            version: null,
            bootError: null,
            uncertainReason: null,
            sessionNotice: null,
          }))
          return { status: 'logged_out' }
        } catch (err) {
          if (err instanceof ConsoleServiceError) {
            // 401 说明服务端会话已经失效，按已退出安全清理本地状态
            if (err.status === 401) {
              transitionEpochAndClearCache('', (nextEpoch) => ({
                ...session,
                phase: 'unauthenticated',
                authenticated: false,
                sessionEpoch: nextEpoch,
                version: null,
                bootError: null,
                uncertainReason: null,
                sessionNotice: null,
              }))
              return { status: 'logged_out' }
            }

            // 超时或网络中断：严禁谎报已退出、严禁自动重放，锁定至 session_uncertain
            if (err.outcomeUnknown) {
              transitionEpochAndClearCache('', (nextEpoch) => ({
                ...session,
                phase: 'session_uncertain',
                authenticated: false,
                sessionEpoch: nextEpoch,
                version: null,
                bootError: null,
                uncertainReason: LOGOUT_UNCERTAIN_REASON,
                sessionNotice: null,
              }))
              return {
                status: 'unknown',
                error: toConsoleErrorInfo(err),
              }
            }

            // 403 / 4xx / 5xx 明确拒绝：严禁谎报已退出，保留当前认证状态
            return {
              status: 'rejected',
              error: toConsoleErrorInfo(err),
            }
          }

          return {
            status: 'rejected',
            error: toConsoleErrorInfo(err),
          }
        }
      }),

    changePassword: ({ currentPassword, newPassword }: ChangePasswordInput) =>
      enqueueAuthMutation(async () => {
        const requestEpoch = sessionEpoch
        isPasswordChangeInFlight = true
        deferredUnauthorizedEpoch = null

        try {
          // 改密写请求绝不自动重试
          const res = await http.post('/api/auth/password', {
            body: {
              current_password: currentPassword,
              new_password: newPassword,
            },
            csrfToken,
            sessionEpoch: requestEpoch,
            skipUnauthorizedHook: true,
          })

          try {
            parseOkResponse(res.data)
          } catch {
            throw new ConsoleServiceError({
              kind: 'network_unknown',
              status: res.status,
              code: 'invalid_password_change_response',
              message: '修改密码返回了非预期响应，请重新核查会话状态。',
              outcomeUnknown: true,
            })
          }

          // 改密成功：丢弃在途暂缓的 401，递增代次、清空私有 CSRF 与全部缓存
          isPasswordChangeInFlight = false
          deferredUnauthorizedEpoch = null

          transitionEpochAndClearCache('', (nextEpoch) => ({
            ...session,
            phase: 'unauthenticated',
            authenticated: false,
            sessionEpoch: nextEpoch,
            version: null,
            bootError: null,
            uncertainReason: null,
            sessionNotice: PASSWORD_CHANGED_NOTICE,
          }))
        } catch (err) {
          const hadDeferredUnauthorized =
            deferredUnauthorizedEpoch === requestEpoch
          isPasswordChangeInFlight = false
          deferredUnauthorizedEpoch = null

          if (err instanceof ConsoleServiceError) {
            if (err.status === 401 && err.code === 'invalid_credentials') {
              // 当前密码错误：不登出；若在途期间收到其他请求的 401，则在结束后按当前代次核实状态
              if (hadDeferredUnauthorized) {
                void verifySessionAfterDeferredUnauthorized(requestEpoch)
              }
              throw err
            }

            if (err.status === 401) {
              // 非 invalid_credentials 的 401（如 unauthorized）：会话已失效
              handleProtectedUnauthorized(requestEpoch)
              throw err
            }

            if (err.outcomeUnknown) {
              // 超时或网络断连：严禁自动重放，推进代次清缓存并切入 session_uncertain
              transitionEpochAndClearCache('', (nextEpoch) => ({
                ...session,
                phase: 'session_uncertain',
                authenticated: false,
                sessionEpoch: nextEpoch,
                version: null,
                bootError: null,
                uncertainReason: PASSWORD_CHANGE_UNCERTAIN_REASON,
                sessionNotice: null,
              }))
              throw err
            }
          }

          if (hadDeferredUnauthorized) {
            void verifySessionAfterDeferredUnauthorized(requestEpoch)
          }
          throw err
        }
      }),

    clearNotice: () => {
      if (session.sessionNotice === null) return
      commitSession({
        ...session,
        sessionNotice: null,
      })
    },

    setUnauthorizedRedirectHandler: (handler) => {
      unauthorizedRedirectHandler = handler
    },
  }

  async function protectedGet<T = unknown>(
    path: string,
    reqOptions?: Omit<
      AdminRequestOptions,
      'method' | 'body' | 'csrfToken' | 'sessionEpoch'
    >,
  ): Promise<AdminHttpResponse<T>> {
    const requestEpoch = sessionEpoch
    try {
      const response = await http.get<T>(path, {
        ...reqOptions,
        sessionEpoch: requestEpoch,
      })
      // 响应返回后严格核对代次，彻底杜绝旧会话迟到数据回写新会话
      if (requestEpoch !== sessionEpoch || session.phase !== 'authenticated') {
        throw createAbortError('会话已切换，已丢弃过期响应')
      }
      return response
    } catch (err) {
      if (isAbortError(err)) {
        throw err
      }
      if (requestEpoch !== sessionEpoch) {
        throw createAbortError('会话已切换，已丢弃过期请求结果')
      }
      throw err
    }
  }

  async function protectedRequest<T = unknown>(
    path: string,
    reqOptions?: Omit<AdminRequestOptions, 'csrfToken' | 'sessionEpoch'>,
  ): Promise<AdminHttpResponse<T>> {
    const method = reqOptions?.method ?? 'GET'
    const isWrite =
      method === 'POST' ||
      method === 'PUT' ||
      method === 'PATCH' ||
      method === 'DELETE'

    if (session.phase !== 'authenticated' || !session.authenticated) {
      throw new ConsoleServiceError({
        kind: 'unauthorized',
        status: 401,
        code: 'unauthorized',
        message: '未登录或管理员会话已失效，请重新登录',
        outcomeUnknown: false,
      })
    }

    if (isWrite && csrfToken.trim().length === 0) {
      throw new ConsoleServiceError({
        kind: 'csrf_or_origin',
        status: 403,
        code: 'csrf_missing',
        message: '缺少安全校验令牌（CSRF），请刷新页面后重试',
        outcomeUnknown: false,
      })
    }

    const requestEpoch = sessionEpoch
    try {
      const response = await http.request<T>(path, {
        ...reqOptions,
        method,
        ...(isWrite ? { csrfToken } : {}),
        sessionEpoch: requestEpoch,
      })
      // 响应返回后严格核对代次与认证状态，杜绝旧会话迟到结果写回新会话
      if (requestEpoch !== sessionEpoch || session.phase !== 'authenticated') {
        throw createAbortError('会话已切换，已丢弃过期响应')
      }
      return response
    } catch (err) {
      if (isAbortError(err)) {
        throw err
      }
      if (requestEpoch !== sessionEpoch) {
        throw createAbortError('会话已切换，已丢弃过期请求结果')
      }
      throw err
    }
  }

  function protectedPost<T = unknown>(
    path: string,
    reqOptions?: Omit<
      AdminRequestOptions,
      'method' | 'csrfToken' | 'sessionEpoch'
    >,
  ): Promise<AdminHttpResponse<T>> {
    return protectedRequest<T>(path, { ...reqOptions, method: 'POST' })
  }

  function protectedDelete<T = unknown>(
    path: string,
    reqOptions?: Omit<
      AdminRequestOptions,
      'method' | 'csrfToken' | 'sessionEpoch'
    >,
  ): Promise<AdminHttpResponse<T>> {
    return protectedRequest<T>(path, { ...reqOptions, method: 'DELETE' })
  }

  async function protectedBackupDownload(
    idOrFileName: string,
    callerSignal?: AbortSignal,
  ): Promise<BackupDownloadResult> {
    if (callerSignal?.aborted) {
      throw createAbortError()
    }
    if (session.phase !== 'authenticated' || !session.authenticated) {
      throw new ConsoleServiceError({
        kind: 'unauthorized',
        status: 401,
        code: 'unauthorized',
        message: '未登录或管理员会话已失效，请重新登录',
        outcomeUnknown: false,
      })
    }

    const trimmed = String(idOrFileName ?? '').trim()
    if (
      !trimmed ||
      trimmed.length > 255 ||
      trimmed === '.' ||
      trimmed === '..' ||
      trimmed.startsWith('.') ||
      trimmed.includes('/') ||
      trimmed.includes('\\') ||
      trimmed.includes('..') ||
      trimmed.includes(':') ||
      trimmed.includes('%') ||
      hasControlCharacter(trimmed)
    ) {
      throw new ConsoleServiceError({
        kind: 'validation',
        code: 'archive_security_violation',
        message: '备份文件名或标识包含非法字符，已拒绝下载。',
        outcomeUnknown: false,
      })
    }

    const requestEpoch = sessionEpoch
    const isStaleSession = () =>
      requestEpoch !== sessionEpoch ||
      session.phase !== 'authenticated' ||
      !session.authenticated

    const url = buildAdminApiUrl(
      `/api/backups/${encodeURIComponent(trimmed)}/download`,
      { apiBase: http.apiBase },
    )
    const fetchFn = options?.fetchImpl ?? globalThis.fetch
    const timeoutMs = 300_000
    const controller = new AbortController()
    let callerAborted = false
    let timedOut = false

    const onCallerAbort = () => {
      callerAborted = true
      controller.abort()
    }
    if (callerSignal) {
      callerSignal.addEventListener('abort', onCallerAbort, { once: true })
    }
    const timeoutHandle = globalThis.setTimeout(() => {
      timedOut = true
      controller.abort()
    }, timeoutMs)

    try {
      const headers = new Headers()
      headers.set('Accept', 'application/zip, application/octet-stream, application/json')

      let response: Response
      try {
        response = await fetchFn(url, {
          method: 'GET',
          headers,
          credentials: 'same-origin',
          cache: 'no-store',
          redirect: 'manual',
          signal: controller.signal,
        })
      } catch (err) {
        if (callerAborted || callerSignal?.aborted || isAbortError(err)) {
          if (timedOut) {
            throw new ConsoleServiceError({
              kind: 'network_unknown',
              code: 'download_timeout',
              message: '备份归档下载超时或传输中断，请确认网络稳定后重新下载。',
              outcomeUnknown: false,
            })
          }
          throw createAbortError()
        }
        if (isStaleSession()) {
          throw createAbortError('会话已切换，已丢弃过期下载请求')
        }
        throw new ConsoleServiceError({
          kind: 'unavailable',
          code: 'backup_download_interrupted',
          message: '备份归档下载连接中断，文件未完整保存，请重新下载。',
          outcomeUnknown: false,
        })
      }

      if (callerAborted || callerSignal?.aborted || isStaleSession()) {
        throw createAbortError('会话已切换或下载已取消')
      }

      // 严禁跟随重定向，防止下载跳转到不受控目标或登录页 HTML
      if (
        response.type === 'opaqueredirect' ||
        response.redirected === true ||
        (response.status >= 300 && response.status < 400)
      ) {
        throw new ConsoleServiceError({
          kind: 'validation',
          status: response.status || 302,
          code: 'backup_download_redirect_forbidden',
          message: '备份下载接口返回了不受控重定向，已拒绝保存文件。',
          outcomeUnknown: false,
        })
      }

      if (response.status === 401) {
        handleProtectedUnauthorized(requestEpoch)
        throw new ConsoleServiceError({
          kind: 'unauthorized',
          status: 401,
          code: 'unauthorized',
          message: '未登录或管理员会话已失效，请重新登录',
          outcomeUnknown: false,
        })
      }

      const contentTypeHeader = (
        response.headers.get('Content-Type') ?? ''
      ).toLowerCase()
      const primaryContentType = (contentTypeHeader.split(';')[0] ?? '').trim()
      const isJsonResponse =
        primaryContentType === 'application/json' ||
        primaryContentType.endsWith('+json')
      const isAllowedArchiveMime =
        primaryContentType === 'application/zip' ||
        primaryContentType === 'application/x-zip-compressed' ||
        primaryContentType === 'application/octet-stream'

      if (!response.ok) {
        let parsedJson: unknown = undefined
        if (isJsonResponse) {
          try {
            const text = await response.text()
            if (text.trim()) parsedJson = JSON.parse(text) as unknown
          } catch {
            // 忽略 JSON 解析异常，交由 parseApiErrorEnvelope 走状态码兜底
          }
        }
        if (callerAborted || callerSignal?.aborted || isStaleSession()) {
          throw createAbortError('会话已切换或下载已取消')
        }
        const safeErr = parseApiErrorEnvelope(
          response.status,
          parsedJson,
          response.headers.get('Retry-After'),
          { path: '/api/backups/download' },
        )
        throw new ConsoleServiceError({
          kind: safeErr.kind,
          status: safeErr.status,
          code: safeErr.code,
          errorType: safeErr.errorType,
          elapsedMs: safeErr.elapsedMs,
          message: safeErr.message,
          retryAfterSeconds: safeErr.retryAfterSeconds,
          outcomeUnknown: false,
        })
      }

      // 2xx 严格白名单校验 MIME，拒绝 JSON / HTML / text/plain / XML 等非归档响应，防止反代错误页被存为损坏压缩包
      if (!isAllowedArchiveMime) {
        let parsedJson: unknown = undefined
        if (isJsonResponse) {
          try {
            const text = await response.text()
            if (text.trim()) parsedJson = JSON.parse(text) as unknown
          } catch {
            // 忽略
          }
        }
        const safeErr = parseApiErrorEnvelope(
          500,
          parsedJson,
          null,
          { path: '/api/backups/download' },
        )
        throw new ConsoleServiceError({
          kind: 'server_error',
          status: response.status,
          code: safeErr.code ?? 'unexpected_download_content_type',
          message:
            safeErr.code !== null
              ? safeErr.message
              : '服务端返回了非归档响应类型，已拦截保存以防生成损坏压缩包。',
          outcomeUnknown: false,
        })
      }

      let rawBlob: Blob
      try {
        rawBlob = await response.blob()
      } catch (err) {
        if (isStaleSession()) {
          throw createAbortError('会话已切换，已丢弃过期下载流')
        }
        if (callerAborted || callerSignal?.aborted || isAbortError(err)) {
          if (timedOut) {
            throw new ConsoleServiceError({
              kind: 'network_unknown',
              code: 'download_timeout',
              message: '备份归档下载流超时中断，文件未完整传输，请重试。',
              outcomeUnknown: false,
            })
          }
          throw createAbortError()
        }
        throw new ConsoleServiceError({
          kind: 'unavailable',
          code: 'backup_download_interrupted',
          message: '读取备份归档下载流中断，文件未完整保存，请重试。',
          outcomeUnknown: false,
        })
      }

      if (callerAborted || callerSignal?.aborted || isStaleSession()) {
        throw createAbortError('会话已切换，已丢弃过期下载流')
      }

      if (rawBlob.size <= 0) {
        throw new ConsoleServiceError({
          kind: 'server_error',
          status: response.status,
          code: 'empty_backup_download',
          message: '下载得到的备份归档为空文件，已阻止保存。',
          outcomeUnknown: false,
        })
      }

      // 校验声明的 Content-Length（如有），发现半截流立即拒绝保存
      const contentLengthHeader = response.headers.get('Content-Length')
      if (contentLengthHeader && /^[0-9]+$/.test(contentLengthHeader.trim())) {
        const declaredLen = Number.parseInt(contentLengthHeader.trim(), 10)
        if (Number.isSafeInteger(declaredLen) && declaredLen > 0 && rawBlob.size < declaredLen) {
          throw new ConsoleServiceError({
            kind: 'unavailable',
            status: response.status,
            code: 'backup_download_interrupted',
            message: `备份归档下载不完整（仅收到 ${rawBlob.size} / ${declaredLen} 字节），已拒绝保存损坏文件，请重新下载。`,
            outcomeUnknown: false,
          })
        }
      }

      const resolvedFileName = extractSafeDownloadFileName(
        response.headers.get('Content-Disposition'),
        trimmed,
      )

      return {
        blob: rawBlob,
        fileName: resolvedFileName,
        contentType: primaryContentType || 'application/octet-stream',
        sizeBytes: rawBlob.size,
      }
    } finally {
      globalThis.clearTimeout(timeoutHandle)
      if (callerSignal) {
        callerSignal.removeEventListener('abort', onCallerAbort)
      }
    }
  }

  return {
    auth,
    http,
    getSessionEpoch: () => sessionEpoch,
    handleProtectedUnauthorized,
    protectedGet,
    protectedRequest,
    protectedPost,
    protectedDelete,
    protectedMediaFetch: privateMedia.fetchPrivateMediaBlob,
    protectedBackupDownload,
  }
}

function hasControlCharacter(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i)
    if (code <= 0x1f || code === 0x7f) {
      return true
    }
  }
  return false
}

function extractSafeDownloadFileName(
  disposition: string | null,
  fallback: string,
): string {
  const sanitizeName = (candidate: string): string | null => {
    const cleaned = candidate.trim().replace(/^["']|["']$/g, '')
    if (
      !cleaned ||
      cleaned.length > 255 ||
      cleaned === '.' ||
      cleaned === '..' ||
      cleaned.includes('/') ||
      cleaned.includes('\\') ||
      cleaned.includes('..') ||
      hasControlCharacter(cleaned)
    ) {
      return null
    }
    return cleaned
  }

  if (disposition) {
    const utf8Match = /filename\*\s*=\s*UTF-8''([^;]+)/i.exec(disposition)
    if (utf8Match?.[1]) {
      try {
        const decoded = decodeURIComponent(utf8Match[1].trim())
        const safe = sanitizeName(decoded)
        if (safe) return safe
      } catch {
        // 回退至普通 filename
      }
    }
    const plainMatch = /filename\s*=\s*(?:"([^"]+)"|([^;]+))/i.exec(disposition)
    const rawName = plainMatch?.[1] ?? plainMatch?.[2]
    if (rawName) {
      const safe = sanitizeName(rawName)
      if (safe) return safe
    }
  }

  return sanitizeName(fallback) ?? 'backup.zip'
}

export function createRealAuthService(
  queryClient: QueryClient,
  options?: RealAuthServiceOptions,
): ConsoleAuthService {
  return createRealAuthRuntime(queryClient, options).auth
}

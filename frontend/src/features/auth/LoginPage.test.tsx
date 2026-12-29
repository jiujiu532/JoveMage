import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ConsoleServiceError,
  type AuthSession,
  type ConsoleAuthService,
  type ConsoleDataSource,
} from '@/contracts/console'
import {
  ConsoleServicesProvider,
  type ConsoleServices,
} from '@/contracts/context'
import { resetThemeForTest } from '@/lib/theme'
import {
  AuthBootCheckingView,
  AuthBootErrorView,
  SessionUncertainView,
} from './AuthGateViews'
import { LoginPage } from './LoginPage'

function createDeferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function createAuthMockServices(options?: {
  isDemoPreview?: boolean
  sessionNotice?: string | null
  loginImpl?: (password: string, signal?: AbortSignal) => Promise<AuthSession>
}) {
  const isDemoPreview = options?.isDemoPreview ?? true
  let session: AuthSession = {
    phase: 'unauthenticated',
    authenticated: false,
    sessionEpoch: 1,
    displayName: isDemoPreview ? '管理员（模拟预览）' : '管理员',
    version: isDemoPreview ? __APP_VERSION__ : null,
    isDemoPreview,
    setup: {
      state: 'installed',
      database: null,
    },
    bootError: null,
    uncertainReason: null,
    sessionNotice: options?.sessionNotice ?? null,
  }

  const listeners = new Set<() => void>()
  const notify = () => {
    listeners.forEach((fn) => fn())
  }

  const login = vi.fn(
    options?.loginImpl ??
      (async (password: string) => {
        if (isDemoPreview && password !== 'demo') {
          throw new Error('演示密码不正确，请输入公开示例密码 demo 进入。')
        }
        session = {
          ...session,
          phase: 'authenticated',
          authenticated: true,
          sessionEpoch: session.sessionEpoch + 1,
          sessionNotice: null,
        }
        notify()
        return session
      }),
  )

  const clearNotice = vi.fn(() => {
    if (!session.sessionNotice) return
    session = { ...session, sessionNotice: null }
    notify()
  })

  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: (listener) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    initialize: vi.fn(async () => session),
    recheckSetup: vi.fn(async () => session),
    recheckSession: vi.fn(async () => session),
    login,
    logout: vi.fn(async () => ({ status: 'logged_out' as const })),
    clearNotice,
  }

  const dataSource: ConsoleDataSource = {
    mode: isDemoPreview ? 'demo' : 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    getAccountDetail: vi.fn(),
  }

  const services: ConsoleServices = { auth, dataSource }
  return { services, login, clearNotice, getSession: () => session }
}

describe('LoginPage', () => {
  beforeEach(() => {
    window.localStorage.clear()
    window.sessionStorage.clear()
    document.documentElement.classList.remove('dark', 'theme-transitioning')
    delete document.documentElement.dataset.theme
    resetThemeForTest()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('渲染品牌、模拟预览提示与显隐密码，不包含英文宣传大字', async () => {
    const user = userEvent.setup()
    const { services } = createAuthMockServices()

    render(
      <ConsoleServicesProvider value={services}>
        <LoginPage redirectTo="/" onLoginSuccess={vi.fn()} />
      </ConsoleServicesProvider>,
    )

    expect(screen.getByText('JoveMage')).toBeInTheDocument()
    expect(screen.getByText(`v${__APP_VERSION__}`)).toBeInTheDocument()
    expect(screen.getAllByText('模拟预览').length).toBeGreaterThanOrEqual(1)
    expect(
      screen.getByText(/模拟预览模式：请输入公开示例密码/),
    ).toBeInTheDocument()
    expect(screen.queryByText(/FORM FOLLOWS FUNCTION/i)).not.toBeInTheDocument()

    const input = screen.getByLabelText('管理员密码')
    expect(input).toHaveAttribute('type', 'password')
    expect(input).toHaveAttribute('autocomplete', 'off')

    const toggleBtn = screen.getByRole('button', { name: '显示密码' })
    await user.click(toggleBtn)
    expect(input).toHaveAttribute('type', 'text')
    expect(
      screen.getByRole('button', { name: '隐藏密码' }),
    ).toBeInTheDocument()
  })

  it('空提交显示 Zod 校验提示并将焦点回到密码框', async () => {
    const user = userEvent.setup()
    const { services, login } = createAuthMockServices()

    render(
      <ConsoleServicesProvider value={services}>
        <LoginPage redirectTo="/" onLoginSuccess={vi.fn()} />
      </ConsoleServicesProvider>,
    )

    const submitBtn = screen.getByRole('button', { name: '进入控制台' })
    await user.click(submitBtn)

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('请输入演示密码')
    expect(login).not.toHaveBeenCalled()
    expect(screen.getByLabelText('管理员密码')).toHaveFocus()
  })

  it('错误密码提交后展示行内错误、清空输入并立即回焦密码框', async () => {
    const user = userEvent.setup()
    const onLoginSuccess = vi.fn()
    const { services, login } = createAuthMockServices()

    render(
      <ConsoleServicesProvider value={services}>
        <LoginPage redirectTo="/" onLoginSuccess={onLoginSuccess} />
      </ConsoleServicesProvider>,
    )

    const input = screen.getByLabelText('管理员密码')
    await user.type(input, 'wrong-pass')
    await user.click(screen.getByRole('button', { name: '进入控制台' }))

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('演示密码不正确')
    expect(login).toHaveBeenCalledWith('wrong-pass', expect.any(AbortSignal))
    expect(onLoginSuccess).not.toHaveBeenCalled()
    expect(input).toHaveValue('')
    expect(input).toHaveFocus()
  })

  it('连续快速按回车提交仅发起一次 auth.login 调用并显示提交中状态', async () => {
    const user = userEvent.setup()
    const deferred = createDeferred<AuthSession>()
    const onLoginSuccess = vi.fn()
    const { services, login, getSession } = createAuthMockServices({
      loginImpl: () => deferred.promise,
    })

    render(
      <ConsoleServicesProvider value={services}>
        <LoginPage
          redirectTo="/accounts?channel=vivify&status=limited"
          onLoginSuccess={onLoginSuccess}
        />
      </ConsoleServicesProvider>,
    )

    const input = screen.getByLabelText('管理员密码')
    await user.type(input, 'demo')

    // 同一帧连续触发两次表单提交，模拟连按回车
    const form = input.closest('form')!
    fireEvent.submit(form)
    fireEvent.submit(form)

    await waitFor(() => {
      expect(login).toHaveBeenCalledTimes(1)
    })
    expect(screen.getByRole('button', { name: '正在进入...' })).toBeDisabled()

    // 提交进行中再次触发提交依然被拦截
    fireEvent.submit(form)
    expect(login).toHaveBeenCalledTimes(1)

    deferred.resolve({
      ...getSession(),
      phase: 'authenticated',
      authenticated: true,
      sessionEpoch: 2,
    })
    await waitFor(() => {
      expect(onLoginSuccess).toHaveBeenCalledWith(
        '/accounts?channel=vivify&status=limited',
      )
    })
    expect(onLoginSuccess).toHaveBeenCalledTimes(1)
  })

  it('输入 demo 登录成功按白名单清洗回跳地址，且不保存密码至本地存储', async () => {
    const user = userEvent.setup()
    const onLoginSuccess = vi.fn()
    const { services } = createAuthMockServices()

    render(
      <ConsoleServicesProvider value={services}>
        <LoginPage
          redirectTo="https://evil.example/accounts?password=secret"
          onLoginSuccess={onLoginSuccess}
        />
      </ConsoleServicesProvider>,
    )

    const input = screen.getByLabelText('管理员密码')
    await user.type(input, 'demo{Enter}')

    await waitFor(() => {
      expect(onLoginSuccess).toHaveBeenCalledWith('/')
    })

    // 不向 localStorage 或 sessionStorage 写入密码
    expect(JSON.stringify(window.localStorage)).not.toContain('demo')
    expect(JSON.stringify(window.sessionStorage)).not.toContain('demo')
  })

  it('登录页顶部支持切换主题', async () => {
    const { services } = createAuthMockServices()

    render(
      <ConsoleServicesProvider value={services}>
        <LoginPage redirectTo="/" onLoginSuccess={vi.fn()} />
      </ConsoleServicesProvider>,
    )

    expect(document.documentElement.classList.contains('dark')).toBe(true)
    fireEvent.click(
      screen.getByRole('button', { name: '切换到暖棉纸浅色主题' }),
      { clientX: 300, clientY: 20 },
    )
    expect(document.documentElement.classList.contains('dark')).toBe(false)
    expect(window.localStorage.getItem('jm-f0:theme-mode')).toBe('light')
  })

  describe('真实模式行为（无模拟提示、sessionNotice、429 倒计时、401/403/503 分流）', () => {
    it('真实模式零模拟预览文字或示例密码提示，展示 sessionNotice 并在提交新登录时清除', async () => {
      const user = userEvent.setup()
      const onLoginSuccess = vi.fn()
      const { services, clearNotice, login } = createAuthMockServices({
        isDemoPreview: false,
        sessionNotice: '管理员密码已更新，请使用新密码重新登录',
      })

      render(
        <ConsoleServicesProvider value={services}>
          <LoginPage redirectTo="/" onLoginSuccess={onLoginSuccess} />
        </ConsoleServicesProvider>,
      )

      expect(screen.queryByText(/模拟预览/)).not.toBeInTheDocument()
      expect(screen.queryByText(/demo/i)).not.toBeInTheDocument()
      expect(screen.getByRole('status')).toHaveTextContent(
        '管理员密码已更新，请使用新密码重新登录',
      )

      // 空提交提示「请输入管理员密码」而非演示密码
      await user.click(screen.getByRole('button', { name: '进入控制台' }))
      expect(await screen.findByRole('alert')).toHaveTextContent(
        '请输入管理员密码',
      )
      expect(login).not.toHaveBeenCalled()

      // 提交真实密码时清除 sessionNotice 并登录成功
      await user.type(screen.getByLabelText('管理员密码'), 'RealAdminPass!')
      await user.click(screen.getByRole('button', { name: '进入控制台' }))

      await waitFor(() => {
        expect(clearNotice).toHaveBeenCalledTimes(1)
        expect(onLoginSuccess).toHaveBeenCalledWith('/')
      })
    })

    it('429 限流按 retryAfterSeconds 启动每秒倒计时禁用提交，归零后恢复可提交并保留提示', async () => {
      vi.useFakeTimers()
      const { services, login } = createAuthMockServices({
        isDemoPreview: false,
        loginImpl: async () => {
          throw new ConsoleServiceError({
            kind: 'rate_limited',
            status: 429,
            code: 'rate_limited',
            message: '登录尝试过于频繁，请在 3 秒后重试',
            retryAfterSeconds: 3,
          })
        },
      })

      render(
        <ConsoleServicesProvider value={services}>
          <LoginPage redirectTo="/" onLoginSuccess={vi.fn()} />
        </ConsoleServicesProvider>,
      )

      const input = screen.getByLabelText('管理员密码')
      fireEvent.change(input, { target: { value: 'SecretPass1' } })
      const form = input.closest('form')!
      await act(async () => {
        fireEvent.submit(form)
        await Promise.resolve()
      })

      expect(login).toHaveBeenCalledTimes(1)
      expect(
        screen.getByRole('button', { name: '请在 3 秒后重试' }),
      ).toBeDisabled()
      expect(screen.getByRole('alert')).toHaveTextContent('请在 3 秒后重试')

      // 冷却中再次提交被拦截
      await act(async () => {
        fireEvent.submit(form)
        await Promise.resolve()
      })
      expect(login).toHaveBeenCalledTimes(1)

      // 推进 1 秒 -> 剩 2 秒
      await act(async () => {
        vi.advanceTimersByTime(1000)
      })
      expect(
        screen.getByRole('button', { name: '请在 2 秒后重试' }),
      ).toBeDisabled()

      // 推进 1 秒 -> 剩 1 秒
      await act(async () => {
        vi.advanceTimersByTime(1000)
      })
      expect(
        screen.getByRole('button', { name: '请在 1 秒后重试' }),
      ).toBeDisabled()

      // 再推进 1 秒 -> 倒计时归零，按钮恢复可提交且保留限流提示
      await act(async () => {
        vi.advanceTimersByTime(1000)
      })
      const submitBtn = screen.getByRole('button', { name: '进入控制台' })
      expect(submitBtn).toBeEnabled()
      expect(screen.getByRole('alert')).toHaveTextContent('登录尝试过于频繁')
    })

    it('401 invalid_credentials 清空密码并回焦；403/503 展示白名单安全提示且卸载中止在途请求', async () => {
      const user = userEvent.setup()

      // 1. 401 密码错误 -> 清空密码并回焦
      {
        const { services } = createAuthMockServices({
          isDemoPreview: false,
          loginImpl: async () => {
            throw new ConsoleServiceError({
              kind: 'invalid_credentials',
              status: 401,
              code: 'invalid_credentials',
              message: '管理员密码不正确，请检查后重试',
            })
          },
        })

        const view = render(
          <ConsoleServicesProvider value={services}>
            <LoginPage redirectTo="/" onLoginSuccess={vi.fn()} />
          </ConsoleServicesProvider>,
        )

        const input = screen.getByLabelText('管理员密码')
        await user.type(input, 'WrongAdminPw')
        await user.click(screen.getByRole('button', { name: '进入控制台' }))

        expect(await screen.findByRole('alert')).toHaveTextContent(
          '管理员密码不正确，请检查后重试',
        )
        expect(input).toHaveValue('')
        expect(input).toHaveFocus()
        view.unmount()
      }

      // 2. 403 同源拒绝与 503 维护态 -> 展示明确中文提示
      {
        let attempt = 0
        const { services } = createAuthMockServices({
          isDemoPreview: false,
          loginImpl: async () => {
            attempt += 1
            if (attempt === 1) {
              throw new ConsoleServiceError({
                kind: 'csrf_or_origin',
                status: 403,
                code: 'origin_forbidden',
                message: '同源校验未通过，请通过同源管理控制台页面重试',
              })
            }
            throw new ConsoleServiceError({
              kind: 'maintenance',
              status: 503,
              code: 'maintenance_mode',
              message: '系统当前处于维护模式，请稍后重试',
            })
          },
        })

        const view = render(
          <ConsoleServicesProvider value={services}>
            <LoginPage redirectTo="/" onLoginSuccess={vi.fn()} />
          </ConsoleServicesProvider>,
        )

        const input = screen.getByLabelText('管理员密码')
        await user.type(input, 'ValidPass99')
        await user.click(screen.getByRole('button', { name: '进入控制台' }))
        expect(await screen.findByRole('alert')).toHaveTextContent(
          '同源校验未通过',
        )

        await user.click(screen.getByRole('button', { name: '进入控制台' }))
        expect(await screen.findByRole('alert')).toHaveTextContent(
          '系统当前处于维护模式',
        )
        view.unmount()
      }

      // 3. 卸载时中止在途请求
      {
        let capturedSignal: AbortSignal | undefined
        const deferred = createDeferred<AuthSession>()
        const { services } = createAuthMockServices({
          isDemoPreview: false,
          loginImpl: (_password, signal) => {
            capturedSignal = signal
            return deferred.promise
          },
        })

        const view = render(
          <ConsoleServicesProvider value={services}>
            <LoginPage redirectTo="/" onLoginSuccess={vi.fn()} />
          </ConsoleServicesProvider>,
        )

        await user.type(screen.getByLabelText('管理员密码'), 'AbortTestPw')
        await user.click(screen.getByRole('button', { name: '进入控制台' }))

        await waitFor(() => {
          expect(capturedSignal).toBeDefined()
        })
        expect(capturedSignal?.aborted).toBe(false)
        view.unmount()
        expect(capturedSignal?.aborted).toBe(true)
      }
    })
  })
})

describe('AuthGateViews', () => {
  afterEach(() => {
    vi.useRealTimers()
  })

  it('AuthBootCheckingView 延迟 150ms 后才显示加载提示，避免快网闪屏', async () => {
    vi.useFakeTimers()
    render(<AuthBootCheckingView />)

    expect(screen.queryByRole('status')).not.toBeInTheDocument()

    await act(async () => {
      vi.advanceTimersByTime(140)
    })
    expect(screen.queryByRole('status')).not.toBeInTheDocument()

    await act(async () => {
      vi.advanceTimersByTime(20)
    })
    expect(screen.getByRole('status')).toHaveTextContent('正在核查服务与会话状态')
  })

  it('AuthBootErrorView 展示明确错误与重试按钮，不渲染首装或登录表单', async () => {
    const user = userEvent.setup()
    const onRetry = vi.fn()

    render(
      <AuthBootErrorView
        error={{
          kind: 'unavailable',
          status: 503,
          message: '管理服务暂不可用，请检查进程状态后重试',
        }}
        isRetrying={false}
        onRetry={onRetry}
      />,
    )

    expect(screen.getByRole('alert')).toHaveTextContent(
      '管理服务暂不可用，请检查进程状态后重试',
    )
    expect(screen.queryByLabelText(/管理员密码/)).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: '重试连接' }))
    expect(onRetry).toHaveBeenCalledTimes(1)
  })

  it('SessionUncertainView 仅提供只读重新核查会话状态按钮', async () => {
    const user = userEvent.setup()
    const onRecheck = vi.fn()

    render(
      <SessionUncertainView
        reason="退出登录请求超时，无法确认服务端是否已撤销会话"
        isRechecking={false}
        onRecheck={onRecheck}
      />,
    )

    expect(screen.getByRole('alert')).toHaveTextContent(
      '退出登录请求超时，无法确认服务端是否已撤销会话',
    )
    const recheckBtn = screen.getByRole('button', {
      name: '重新核查会话状态',
    })
    await user.click(recheckBtn)
    expect(onRecheck).toHaveBeenCalledTimes(1)
  })
})

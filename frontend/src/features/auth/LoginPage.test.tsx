import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type {
  AuthSession,
  ConsoleAuthService,
  ConsoleDataSource,
} from '@/contracts/console'
import {
  ConsoleServicesProvider,
  type ConsoleServices,
} from '@/contracts/context'
import { resetThemeForTest } from '@/lib/theme'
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

function createAuthMockServices(
  loginImpl?: (password: string, signal?: AbortSignal) => Promise<AuthSession>,
) {
  const session: AuthSession = {
    authenticated: false,
    sessionEpoch: 1,
    displayName: '管理员（模拟预览）',
    isDemoPreview: true,
  }

  const login = vi.fn(
    loginImpl ??
      (async (password: string) => {
        if (password !== 'demo') {
          throw new Error('演示密码不正确，请输入公开示例密码 demo 进入。')
        }
        return {
          ...session,
          authenticated: true,
          sessionEpoch: 2,
        }
      }),
  )

  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: () => () => {},
    login,
    logout: vi.fn(),
  }

  const dataSource: ConsoleDataSource = {
    getOverviewSnapshot: vi.fn(),
    listAccounts: vi.fn(),
    getAccountDetail: vi.fn(),
  }

  const services: ConsoleServices = { auth, dataSource }
  return { services, login, session }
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
    const { services, login, session } = createAuthMockServices(
      () => deferred.promise,
    )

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

    deferred.resolve({ ...session, authenticated: true, sessionEpoch: 2 })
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
})

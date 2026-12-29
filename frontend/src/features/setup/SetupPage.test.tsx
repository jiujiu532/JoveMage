import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ConsoleServiceError,
  type AuthSession,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type SetupBackend,
  type SetupDatabaseInfo,
  type SetupSubmitInput,
} from '@/contracts/console'
import {
  ConsoleServicesProvider,
  type ConsoleServices,
} from '@/contracts/context'
import { resetThemeForTest } from '@/lib/theme'
import { SetupPage } from './SetupPage'

function createDeferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function createSetupMockServices(options?: {
  phase?: AuthSession['phase']
  setupState?: AuthSession['setup']['state']
  database?: SetupDatabaseInfo | null
  completeSetupImpl?: (
    input: SetupSubmitInput,
    signal?: AbortSignal,
  ) => Promise<AuthSession>
  recheckSetupImpl?: (signal?: AbortSignal) => Promise<AuthSession>
}) {
  const defaultDb: SetupDatabaseInfo = {
    backend: 'sqlite',
    backendManagedByEnv: false,
    dsnManagedByEnv: false,
    supportedBackends: ['sqlite', 'mysql', 'postgres'],
  }

  let session: AuthSession = {
    phase: options?.phase ?? 'setup_required',
    authenticated: false,
    sessionEpoch: 1,
    displayName: '管理员',
    version: null,
    isDemoPreview: false,
    setup: {
      state: options?.setupState ?? 'needs_setup',
      database: options?.database === undefined ? defaultDb : options.database,
    },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
  }

  const listeners = new Set<() => void>()
  const setSession = (next: AuthSession) => {
    session = next
    listeners.forEach((fn) => fn())
  }

  const installedSession = (): AuthSession => ({
    ...session,
    phase: 'unauthenticated',
    authenticated: false,
    setup: { state: 'installed', database: null },
  })

  const completeSetup = vi.fn(
    options?.completeSetupImpl ??
      (async () => {
        const next = installedSession()
        setSession(next)
        return next
      }),
  )

  const recheckSetup = vi.fn(
    options?.recheckSetupImpl ?? (async () => session),
  )

  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: (listener) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    initialize: vi.fn(async () => session),
    recheckSetup,
    recheckSession: vi.fn(async () => session),
    completeSetup,
    login: vi.fn(async () => session),
    logout: vi.fn(async () => ({ status: 'logged_out' as const })),
    clearNotice: vi.fn(),
  }

  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
  }

  const services: ConsoleServices = { auth, dataSource }
  return { services, completeSetup, recheckSetup, setSession, installedSession }
}

describe('SetupPage', () => {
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

  it('SQLite 与 MySQL / PostgreSQL 切换时严格隔离端口与 TLS 选项，切回 SQLite 清空外库字段且零原生 select', async () => {
    const user = userEvent.setup()
    const onSetupCompleted = vi.fn()
    const { services, completeSetup } = createSetupMockServices()

    const { container } = render(
      <ConsoleServicesProvider value={services}>
        <SetupPage onSetupCompleted={onSetupCompleted} />
      </ConsoleServicesProvider>,
    )

    // 无「测试连接」按钮、无自动初始化按钮、无原生 select
    expect(
      screen.queryByRole('button', { name: /测试连接/ }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: /自动初始化/ }),
    ).not.toBeInTheDocument()
    expect(container.querySelectorAll('select')).toHaveLength(0)

    // 切至 MySQL：默认端口 3306、默认 TLS preferred，选项仅 4 个 MySQL 值（使用 Radix Select，无可见原生 select）
    await user.click(screen.getByRole('button', { name: 'MySQL' }))
    expect(screen.getByLabelText('端口')).toHaveValue('3306')
    const tlsTrigger = screen.getByRole('combobox', { name: 'TLS / SSL 模式' })
    expect(tlsTrigger).toHaveTextContent('优先加密（preferred）')
    expect(
      container.querySelectorAll('select:not([aria-hidden="true"])'),
    ).toHaveLength(0)

    await user.click(tlsTrigger)
    expect(
      screen.getByRole('option', { name: '优先加密（preferred）' }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('option', { name: '关闭 TLS（false）' }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('option', { name: '加密跳过证书校验（skip-verify）' }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('option', { name: '强制校验 CA（true）' }),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('option', { name: /verify-full/ }),
    ).not.toBeInTheDocument()
    await user.click(
      screen.getByRole('option', { name: '加密跳过证书校验（skip-verify）' }),
    )

    // 填写 MySQL 字段
    await user.type(screen.getByLabelText('主机地址'), '127.0.0.1')
    await user.type(screen.getByLabelText('数据库名称'), 'jovemage_mysql')
    await user.type(screen.getByLabelText('用户名'), 'root')
    await user.type(screen.getByLabelText('数据库密码'), 'mysql-secret')

    // 切至 PostgreSQL：端口重置为 5432，SSL 重置为 prefer，密码清空，且选项仅 5 个 PostgreSQL 值
    await user.click(screen.getByRole('button', { name: 'PostgreSQL' }))
    expect(screen.getByLabelText('端口')).toHaveValue('5432')
    expect(screen.getByLabelText('数据库密码')).toHaveValue('')
    const pgTlsTrigger = screen.getByRole('combobox', {
      name: 'TLS / SSL 模式',
    })
    expect(pgTlsTrigger).toHaveTextContent('优先加密（prefer）')

    await user.click(pgTlsTrigger)
    expect(
      screen.getByRole('option', { name: '优先加密（prefer）' }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('option', { name: '关闭 SSL（disable）' }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('option', { name: '强制加密（require）' }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('option', { name: '校验 CA（verify-ca）' }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('option', { name: '校验 CA 与域名（verify-full）' }),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('option', { name: /skip-verify/ }),
    ).not.toBeInTheDocument()
    await user.click(
      screen.getByRole('option', { name: '校验 CA 与域名（verify-full）' }),
    )

    // 切回 SQLite：立即清掉全部外库字段
    await user.click(screen.getByRole('button', { name: 'SQLite' }))
    expect(screen.queryByLabelText('主机地址')).not.toBeInTheDocument()

    // 再次切到 MySQL 验证之前填入的 host/database/username 已被 SQLite 切换清空
    await user.click(screen.getByRole('button', { name: 'MySQL' }))
    expect(screen.getByLabelText('主机地址')).toHaveValue('')
    expect(screen.getByLabelText('数据库名称')).toHaveValue('')
    expect(screen.getByLabelText('用户名')).toHaveValue('')
    expect(screen.getByLabelText('端口')).toHaveValue('3306')

    // 切回 SQLite 并提交：payload 仅包含 { backend: 'sqlite' }，无外库字段
    await user.click(screen.getByRole('button', { name: 'SQLite' }))
    await user.type(screen.getByLabelText('设置管理员密码'), 'AdminPass123!')
    await user.type(screen.getByLabelText('确认管理员密码'), 'AdminPass123!')
    await user.click(screen.getByRole('button', { name: '完成安装' }))

    await waitFor(() => {
      expect(completeSetup).toHaveBeenCalledTimes(1)
    })
    expect(completeSetup).toHaveBeenCalledWith(
      {
        adminPassword: 'AdminPass123!',
        confirmPassword: 'AdminPass123!',
        database: { backend: 'sqlite' },
      },
      expect.any(AbortSignal),
    )
    expect(onSetupCompleted).toHaveBeenCalledTimes(1)
    // 成功不自动登录，且表单密码已清空
    expect(services.auth.getSession().authenticated).toBe(false)
    expect(screen.getByLabelText('设置管理员密码')).toHaveValue('')
    expect(screen.getByLabelText('确认管理员密码')).toHaveValue('')
  })

  it('PostgreSQL 结构化参数必填与端口范围校验生效，合法提交发送整数端口与选定 SSL 模式', async () => {
    const user = userEvent.setup()
    const onSetupCompleted = vi.fn()
    const { services, completeSetup } = createSetupMockServices({
      database: {
        backend: 'postgres',
        backendManagedByEnv: false,
        dsnManagedByEnv: false,
        supportedBackends: ['sqlite', 'postgres'] as SetupBackend[],
      },
    })

    render(
      <ConsoleServicesProvider value={services}>
        <SetupPage onSetupCompleted={onSetupCompleted} />
      </ConsoleServicesProvider>,
    )

    // 严格按 supportedBackends 呈现：不应渲染 MySQL 按钮
    expect(screen.getByRole('button', { name: 'SQLite' })).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: 'PostgreSQL' }),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'MySQL' }),
    ).not.toBeInTheDocument()

    await user.type(screen.getByLabelText('设置管理员密码'), 'StrongPass99')
    await user.type(screen.getByLabelText('确认管理员密码'), 'StrongPass99')

    // 非法端口与缺失必填项被拦截
    const portInput = screen.getByLabelText('端口')
    await user.clear(portInput)
    await user.type(portInput, '70000')
    await user.click(screen.getByRole('button', { name: '完成安装' }))

    expect(await screen.findByText('请填写数据库主机地址')).toBeInTheDocument()
    expect(
      screen.getByText('数据库端口必须是 1 到 65535 之间的整数'),
    ).toBeInTheDocument()
    expect(screen.getByText('请填写数据库名称')).toBeInTheDocument()
    expect(screen.getByText('请填写数据库用户名')).toBeInTheDocument()
    expect(completeSetup).not.toHaveBeenCalled()

    // 填齐合法参数并选择 verify-ca
    await user.type(screen.getByLabelText('主机地址'), '  db.internal  ')
    await user.clear(portInput)
    await user.type(portInput, '5433')
    await user.type(screen.getByLabelText('数据库名称'), ' jovemage ')
    await user.type(screen.getByLabelText('用户名'), ' pguser ')
    await user.type(screen.getByLabelText('数据库密码'), ' pg secret ')
    await user.click(screen.getByRole('combobox', { name: 'TLS / SSL 模式' }))
    await user.click(
      screen.getByRole('option', { name: '校验 CA（verify-ca）' }),
    )

    await user.click(screen.getByRole('button', { name: '完成安装' }))

    await waitFor(() => {
      expect(completeSetup).toHaveBeenCalledTimes(1)
    })
    expect(completeSetup).toHaveBeenCalledWith(
      {
        adminPassword: 'StrongPass99',
        confirmPassword: 'StrongPass99',
        database: {
          backend: 'postgres',
          host: 'db.internal',
          port: 5433,
          database: 'jovemage',
          username: 'pguser',
          password: ' pg secret ',
          tlsMode: 'verify-ca',
        },
      },
      expect.any(AbortSignal),
    )
    expect(onSetupCompleted).toHaveBeenCalledTimes(1)
  })

  it('backendManagedByEnv=true 显示环境变量接管徽章并锁定数据库类型切换', async () => {
    const user = userEvent.setup()
    const { services } = createSetupMockServices({
      database: {
        backend: 'mysql',
        backendManagedByEnv: true,
        dsnManagedByEnv: false,
        supportedBackends: ['sqlite', 'mysql', 'postgres'],
      },
    })

    render(
      <ConsoleServicesProvider value={services}>
        <SetupPage onSetupCompleted={vi.fn()} />
      </ConsoleServicesProvider>,
    )

    expect(screen.getByText('环境变量接管')).toBeInTheDocument()
    const sqliteBtn = screen.getByRole('button', { name: 'SQLite' })
    const mysqlBtn = screen.getByRole('button', { name: 'MySQL' })
    const pgBtn = screen.getByRole('button', { name: 'PostgreSQL' })

    expect(sqliteBtn).toBeDisabled()
    expect(mysqlBtn).toBeDisabled()
    expect(pgBtn).toBeDisabled()
    expect(mysqlBtn).toHaveAttribute('aria-pressed', 'true')

    await user.click(sqliteBtn)
    expect(screen.getByLabelText('主机地址')).toBeInTheDocument()
    expect(screen.getByLabelText('端口')).toHaveValue('3306')
  })

  it('dsnManagedByEnv=true 隐藏外库表单且绝不提交 database 覆盖字段', async () => {
    const user = userEvent.setup()
    const onSetupCompleted = vi.fn()
    const { services, completeSetup } = createSetupMockServices({
      database: {
        backend: 'postgres',
        backendManagedByEnv: true,
        dsnManagedByEnv: true,
        supportedBackends: ['sqlite', 'mysql', 'postgres'],
      },
    })

    render(
      <ConsoleServicesProvider value={services}>
        <SetupPage onSetupCompleted={onSetupCompleted} />
      </ConsoleServicesProvider>,
    )

    expect(screen.getByText('环境变量接管')).toBeInTheDocument()
    expect(screen.getByText(/数据库连接已由环境变量接管/)).toBeInTheDocument()
    expect(screen.queryByLabelText('主机地址')).not.toBeInTheDocument()
    expect(screen.queryByLabelText('数据库名称')).not.toBeInTheDocument()

    await user.type(screen.getByLabelText('设置管理员密码'), 'EnvManaged88')
    await user.type(screen.getByLabelText('确认管理员密码'), 'EnvManaged88')
    await user.click(screen.getByRole('button', { name: '完成安装' }))

    await waitFor(() => {
      expect(completeSetup).toHaveBeenCalledTimes(1)
    })
    const submittedPayload = completeSetup.mock.calls[0]?.[0]
    expect(submittedPayload).toEqual({
      adminPassword: 'EnvManaged88',
      confirmPassword: 'EnvManaged88',
    })
    expect('database' in (submittedPayload ?? {})).toBe(false)
    expect(onSetupCompleted).toHaveBeenCalledTimes(1)
  })

  it('按 UTF-8 字节长度校验中文与空白密码，且提交时保留原始前后空白不裁切', async () => {
    const user = userEvent.setup()
    const { services, completeSetup } = createSetupMockServices()

    render(
      <ConsoleServicesProvider value={services}>
        <SetupPage onSetupCompleted={vi.fn()} />
      </ConsoleServicesProvider>,
    )

    const pwInput = screen.getByLabelText('设置管理员密码')
    const confirmInput = screen.getByLabelText('确认管理员密码')
    const submitBtn = screen.getByRole('button', { name: '完成安装' })

    // 1. 纯空白 10 个空格拦截
    await user.type(pwInput, '          ')
    await user.type(confirmInput, '          ')
    await user.click(submitBtn)
    expect(
      await screen.findByText(/管理员密码不能为空白/),
    ).toBeInTheDocument()
    expect(completeSetup).not.toHaveBeenCalled()

    // 2. 2 个汉字 = 6 UTF-8 字节 (< 8) 拦截
    await user.clear(pwInput)
    await user.clear(confirmInput)
    await user.type(pwInput, '中文')
    await user.type(confirmInput, '中文')
    await user.click(submitBtn)
    expect(
      await screen.findByText(/至少需要 8 字节（UTF-8）/),
    ).toBeInTheDocument()
    expect(completeSetup).not.toHaveBeenCalled()

    // 3. 带首尾空格但确认不一致拦截（禁止 trim 比较）
    await user.clear(pwInput)
    await user.clear(confirmInput)
    await user.type(pwInput, '  中文密  ')
    await user.type(confirmInput, '中文密')
    await user.click(submitBtn)
    expect(
      await screen.findByText('两次输入的管理员密码必须完全一致'),
    ).toBeInTheDocument()
    expect(completeSetup).not.toHaveBeenCalled()

    // 4. 3 个汉字 = 9 UTF-8 字节 (>= 8)，且前后空格原值一致：通过并原样提交不裁切
    await user.clear(confirmInput)
    await user.type(confirmInput, '  中文密  ')
    await user.click(submitBtn)

    await waitFor(() => {
      expect(completeSetup).toHaveBeenCalledTimes(1)
    })
    expect(completeSetup).toHaveBeenCalledWith(
      {
        adminPassword: '  中文密  ',
        confirmPassword: '  中文密  ',
        database: { backend: 'sqlite' },
      },
      expect.any(AbortSignal),
    )
  })

  it('连击或双次同步提交仅发起一次 completeSetup 请求', async () => {
    const user = userEvent.setup()
    const deferred = createDeferred<AuthSession>()
    const onSetupCompleted = vi.fn()
    const { services, completeSetup, installedSession } =
      createSetupMockServices({
        completeSetupImpl: () => deferred.promise,
      })

    render(
      <ConsoleServicesProvider value={services}>
        <SetupPage onSetupCompleted={onSetupCompleted} />
      </ConsoleServicesProvider>,
    )

    const pwInput = screen.getByLabelText('设置管理员密码')
    await user.type(pwInput, 'MutexPass123')
    await user.type(screen.getByLabelText('确认管理员密码'), 'MutexPass123')

    const form = pwInput.closest('form')!
    fireEvent.submit(form)
    fireEvent.submit(form)

    await waitFor(() => {
      expect(completeSetup).toHaveBeenCalledTimes(1)
    })
    expect(
      screen.getByRole('button', { name: '正在初始化实例...' }),
    ).toBeDisabled()

    fireEvent.submit(form)
    expect(completeSetup).toHaveBeenCalledTimes(1)

    deferred.resolve(installedSession())
    await waitFor(() => {
      expect(onSetupCompleted).toHaveBeenCalledTimes(1)
    })
  })

  it('正确分流 409 already_installed / setup_in_progress / setup_interrupted 与 502 数据库连接失败', async () => {
    const user = userEvent.setup()

    // Case 1: 409 already_installed -> 调用 onAlreadyInstalled
    {
      const onAlreadyInstalled = vi.fn()
      const onSetupCompleted = vi.fn()
      const { services } = createSetupMockServices({
        completeSetupImpl: async () => {
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'already_installed',
            message: '实例已完成安装，首次安装入口已永久关闭',
          })
        },
      })

      const view = render(
        <ConsoleServicesProvider value={services}>
          <SetupPage
            onSetupCompleted={onSetupCompleted}
            onAlreadyInstalled={onAlreadyInstalled}
          />
        </ConsoleServicesProvider>,
      )

      await user.type(screen.getByLabelText('设置管理员密码'), 'AdminPass123')
      await user.type(screen.getByLabelText('确认管理员密码'), 'AdminPass123')
      await user.click(screen.getByRole('button', { name: '完成安装' }))

      await waitFor(() => {
        expect(onAlreadyInstalled).toHaveBeenCalledTimes(1)
      })
      expect(onSetupCompleted).not.toHaveBeenCalled()
      view.unmount()
    }

    // Case 2: 409 setup_in_progress -> 展示提示与重检按钮；502 可就地修改后重试
    {
      let attempt = 0
      const onSetupCompleted = vi.fn()
      const { services, recheckSetup, installedSession } =
        createSetupMockServices({
          completeSetupImpl: async () => {
            attempt += 1
            if (attempt === 1) {
              throw new ConsoleServiceError({
                kind: 'unavailable',
                status: 502,
                code: 'database_connection_failed',
                message: '无法连接目标数据库，请检查连接参数、网络与 TLS 设置后重试',
              })
            }
            throw new ConsoleServiceError({
              kind: 'conflict',
              status: 409,
              code: 'setup_in_progress',
              message: '已有安装提交正在执行中',
            })
          },
          recheckSetupImpl: async () => installedSession(),
        })

      const view = render(
        <ConsoleServicesProvider value={services}>
          <SetupPage onSetupCompleted={onSetupCompleted} />
        </ConsoleServicesProvider>,
      )

      await user.type(screen.getByLabelText('设置管理员密码'), 'AdminPass123')
      await user.type(screen.getByLabelText('确认管理员密码'), 'AdminPass123')
      await user.click(screen.getByRole('button', { name: '完成安装' }))

      expect(await screen.findByRole('alert')).toHaveTextContent(
        '无法连接目标数据库',
      )
      // 502 允许修改后重新提交
      const submitBtn = screen.getByRole('button', { name: '完成安装' })
      expect(submitBtn).toBeEnabled()
      await user.click(submitBtn)

      expect(await screen.findByRole('alert')).toHaveTextContent(
        '已有安装提交正在执行中',
      )
      const recheckBtn = screen.getByRole('button', {
        name: '重新检查安装状态',
      })
      await user.click(recheckBtn)
      await waitFor(() => {
        expect(recheckSetup).toHaveBeenCalledTimes(1)
        expect(onSetupCompleted).toHaveBeenCalledTimes(1)
      })
      view.unmount()
    }

    // Case 3: 409 setup_interrupted -> 自动切至中断锁定视图（无表单无提交按钮）
    {
      const { services } = createSetupMockServices({
        completeSetupImpl: async () => {
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'setup_interrupted',
            message: '首次安装在中途中断并已锁定',
          })
        },
      })

      render(
        <ConsoleServicesProvider value={services}>
          <SetupPage onSetupCompleted={vi.fn()} />
        </ConsoleServicesProvider>,
      )

      await user.type(screen.getByLabelText('设置管理员密码'), 'AdminPass123')
      await user.type(screen.getByLabelText('确认管理员密码'), 'AdminPass123')
      await user.click(screen.getByRole('button', { name: '完成安装' }))

      expect(
        await screen.findByText(/首次安装在中途中断，已锁定已写入凭据/),
      ).toBeInTheDocument()
      expect(
        screen.queryByRole('button', { name: '完成安装' }),
      ).not.toBeInTheDocument()
      expect(
        screen.queryByLabelText('设置管理员密码'),
      ).not.toBeInTheDocument()
    }
  })

  it('超时或结果未知错误（outcomeUnknown=true）立即锁定禁止重复 POST，仅允许重新检查安装状态', async () => {
    const user = userEvent.setup()
    const onSetupCompleted = vi.fn()
    const { services, completeSetup, recheckSetup, installedSession } =
      createSetupMockServices({
        completeSetupImpl: async () => {
          throw new ConsoleServiceError({
            kind: 'unavailable',
            status: 503,
            code: 'setup_timeout',
            message: '初始化超时或已取消',
            outcomeUnknown: true,
          })
        },
        recheckSetupImpl: async () => installedSession(),
      })

    render(
      <ConsoleServicesProvider value={services}>
        <SetupPage onSetupCompleted={onSetupCompleted} />
      </ConsoleServicesProvider>,
    )

    const pwInput = screen.getByLabelText('设置管理员密码')
    await user.type(pwInput, 'TimeoutPass123')
    await user.type(screen.getByLabelText('确认管理员密码'), 'TimeoutPass123')
    await user.click(screen.getByRole('button', { name: '完成安装' }))

    expect(
      await screen.findByText(
        /安装结果未知，服务器可能已完成或正在写入，请先重新检查安装状态/,
      ),
    ).toBeInTheDocument()

    // 提交按钮被禁用，即使强制触发表单 submit 也绝不再 POST
    const submitBtn = screen.getByRole('button', { name: '完成安装' })
    expect(submitBtn).toBeDisabled()
    fireEvent.submit(pwInput.closest('form')!)
    expect(completeSetup).toHaveBeenCalledTimes(1)

    // 仅允许通过重新检查安装状态确认后续走向
    await user.click(screen.getByRole('button', { name: '重新检查安装状态' }))
    await waitFor(() => {
      expect(recheckSetup).toHaveBeenCalledTimes(1)
      expect(onSetupCompleted).toHaveBeenCalledTimes(1)
    })
  })

  it('中断锁定态不渲染安装表单或提交按钮，重检发现已安装时触发 onSetupCompleted', async () => {
    const user = userEvent.setup()
    const onSetupCompleted = vi.fn()
    const { services, recheckSetup, installedSession } =
      createSetupMockServices({
        phase: 'setup_interrupted',
        setupState: 'interrupted',
        database: null,
        recheckSetupImpl: async () => installedSession(),
      })

    render(
      <ConsoleServicesProvider value={services}>
        <SetupPage onSetupCompleted={onSetupCompleted} />
      </ConsoleServicesProvider>,
    )

    expect(
      screen.getByText(/首次安装在中途中断，已锁定已写入凭据禁止覆写或重新认领/),
    ).toBeInTheDocument()
    expect(screen.queryByLabelText('设置管理员密码')).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: '完成安装' }),
    ).not.toBeInTheDocument()

    const recheckBtn = screen.getByRole('button', { name: '重新检查安装状态' })
    await user.click(recheckBtn)

    await waitFor(() => {
      expect(recheckSetup).toHaveBeenCalledTimes(1)
      expect(onSetupCompleted).toHaveBeenCalledTimes(1)
    })
  })
})

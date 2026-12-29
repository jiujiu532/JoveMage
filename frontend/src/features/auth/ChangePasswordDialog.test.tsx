import * as React from 'react'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  ConsoleServiceError,
  type AuthSession,
  type ChangePasswordInput,
  type ConsoleAuthService,
  type ConsoleDataSource,
} from '@/contracts/console'
import {
  ConsoleServicesProvider,
  type ConsoleServices,
} from '@/contracts/context'
import { ChangePasswordDialog } from './ChangePasswordDialog'

function createDeferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function createDialogMockServices(
  changePasswordImpl?: (input: ChangePasswordInput) => Promise<void>,
) {
  const session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: 2,
    displayName: '管理员',
    version: __APP_VERSION__,
    isDemoPreview: false,
    setup: { state: 'installed', database: null },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
  }

  const changePassword = vi.fn(changePasswordImpl ?? (async () => {}))

  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: () => () => {},
    initialize: vi.fn(async () => session),
    recheckSetup: vi.fn(async () => session),
    recheckSession: vi.fn(async () => session),
    login: vi.fn(async () => session),
    logout: vi.fn(async () => ({ status: 'logged_out' as const })),
    changePassword,
  }

  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
  }

  const services: ConsoleServices = { auth, dataSource }
  return { services, changePassword }
}

describe('ChangePasswordDialog', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('校验 UTF-8 字节长度、非空白、不与旧密码相同及原值确认一致，成功提交时保留原值不裁切', async () => {
    const user = userEvent.setup()
    const onOpenChange = vi.fn()
    const onPasswordChanged = vi.fn()
    const { services, changePassword } = createDialogMockServices()

    render(
      <ConsoleServicesProvider value={services}>
        <ChangePasswordDialog
          open
          onOpenChange={onOpenChange}
          onPasswordChanged={onPasswordChanged}
        />
      </ConsoleServicesProvider>,
    )

    const currentInput = screen.getByLabelText('当前管理员密码')
    const newInput = screen.getByLabelText('新管理员密码')
    const confirmInput = screen.getByLabelText('确认新密码')
    const submitBtn = screen.getByRole('button', { name: '确认修改' })

    // 1. 空提交拦截
    await user.click(submitBtn)
    expect(await screen.findByText('请输入当前管理员密码')).toBeInTheDocument()
    expect(
      screen.getByText('请输入新管理员密码，且不能为空白'),
    ).toBeInTheDocument()
    expect(changePassword).not.toHaveBeenCalled()

    // 2. 2 个汉字 = 6 UTF-8 字节 (< 8) 拦截
    await user.type(currentInput, 'OldPass123')
    await user.type(newInput, '中文')
    await user.type(confirmInput, '中文')
    await user.click(submitBtn)
    expect(
      await screen.findByText(/至少需要 8 字节（UTF-8）/),
    ).toBeInTheDocument()
    expect(changePassword).not.toHaveBeenCalled()

    // 3. 与当前密码相同拦截
    await user.clear(newInput)
    await user.clear(confirmInput)
    await user.type(newInput, 'OldPass123')
    await user.type(confirmInput, 'OldPass123')
    await user.click(submitBtn)
    expect(
      await screen.findByText('新密码不能与当前密码相同'),
    ).toBeInTheDocument()
    expect(changePassword).not.toHaveBeenCalled()

    // 4. 确认密码与新密码原值不一致（首尾空格不同）拦截
    await user.clear(newInput)
    await user.clear(confirmInput)
    await user.type(newInput, '  中文密  ')
    await user.type(confirmInput, '中文密')
    await user.click(submitBtn)
    expect(
      await screen.findByText('两次输入的新密码必须完全一致'),
    ).toBeInTheDocument()
    expect(changePassword).not.toHaveBeenCalled()

    // 5. 3 个汉字 = 9 UTF-8 字节且前后空格一致 -> 通过并原样提交，成功后清空并触发回调
    await user.clear(confirmInput)
    await user.type(confirmInput, '  中文密  ')
    await user.click(submitBtn)

    await waitFor(() => {
      expect(changePassword).toHaveBeenCalledTimes(1)
    })
    expect(changePassword).toHaveBeenCalledWith({
      currentPassword: 'OldPass123',
      newPassword: '  中文密  ',
    })
    expect(onOpenChange).toHaveBeenCalledWith(false)
    expect(onPasswordChanged).toHaveBeenCalledTimes(1)
    expect(currentInput).toHaveValue('')
    expect(newInput).toHaveValue('')
    expect(confirmInput).toHaveValue('')
  })

  it('401 invalid_credentials 仅就地报错并清空回焦当前密码，不关闭弹窗、不登出', async () => {
    const user = userEvent.setup()
    const onOpenChange = vi.fn()
    const onPasswordChanged = vi.fn()
    const { services, changePassword } = createDialogMockServices(async () => {
      throw new ConsoleServiceError({
        kind: 'invalid_credentials',
        status: 401,
        code: 'invalid_credentials',
        message: '管理员密码不正确，请检查后重试',
      })
    })

    render(
      <ConsoleServicesProvider value={services}>
        <ChangePasswordDialog
          open
          onOpenChange={onOpenChange}
          onPasswordChanged={onPasswordChanged}
        />
      </ConsoleServicesProvider>,
    )

    const currentInput = screen.getByLabelText('当前管理员密码')
    const newInput = screen.getByLabelText('新管理员密码')
    const confirmInput = screen.getByLabelText('确认新密码')

    await user.type(currentInput, 'WrongCurrent1')
    await user.type(newInput, 'BrandNewPass99')
    await user.type(confirmInput, 'BrandNewPass99')
    await user.click(screen.getByRole('button', { name: '确认修改' }))

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('当前管理员密码不正确，请核对后重试')
    expect(changePassword).toHaveBeenCalledTimes(1)
    expect(currentInput).toHaveValue('')
    expect(currentInput).toHaveFocus()
    // 保留新密码方便修正当前密码，且不关窗不触发改密成功
    expect(newInput).toHaveValue('BrandNewPass99')
    expect(onOpenChange).not.toHaveBeenCalled()
    expect(onPasswordChanged).not.toHaveBeenCalled()
  })

  it('403 CSRF 拒绝在弹窗内展示明确错误，不关窗、不谎报成功', async () => {
    const user = userEvent.setup()
    const onOpenChange = vi.fn()
    const onPasswordChanged = vi.fn()
    const { services } = createDialogMockServices(async () => {
      throw new ConsoleServiceError({
        kind: 'csrf_or_origin',
        status: 403,
        code: 'csrf_invalid',
        message: '安全校验令牌（CSRF）已失效，请刷新页面后重试',
      })
    })

    render(
      <ConsoleServicesProvider value={services}>
        <ChangePasswordDialog
          open
          onOpenChange={onOpenChange}
          onPasswordChanged={onPasswordChanged}
        />
      </ConsoleServicesProvider>,
    )

    await user.type(screen.getByLabelText('当前管理员密码'), 'OldPass123')
    await user.type(screen.getByLabelText('新管理员密码'), 'NewPass12345')
    await user.type(screen.getByLabelText('确认新密码'), 'NewPass12345')
    await user.click(screen.getByRole('button', { name: '确认修改' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      '安全校验令牌（CSRF）已失效',
    )
    expect(onOpenChange).not.toHaveBeenCalled()
    expect(onPasswordChanged).not.toHaveBeenCalled()
  })

  it('outcomeUnknown=true 时清空输入并关闭弹窗交由根壳展示结果未知锁定视图，且不调用 onPasswordChanged', async () => {
    const user = userEvent.setup()
    const onOpenChange = vi.fn()
    const onPasswordChanged = vi.fn()
    const { services } = createDialogMockServices(async () => {
      throw new ConsoleServiceError({
        kind: 'network_unknown',
        message: '网络中断，无法确认密码修改结果',
        outcomeUnknown: true,
      })
    })

    render(
      <ConsoleServicesProvider value={services}>
        <ChangePasswordDialog
          open
          onOpenChange={onOpenChange}
          onPasswordChanged={onPasswordChanged}
        />
      </ConsoleServicesProvider>,
    )

    const currentInput = screen.getByLabelText('当前管理员密码')
    const newInput = screen.getByLabelText('新管理员密码')
    const confirmInput = screen.getByLabelText('确认新密码')

    await user.type(currentInput, 'OldPass123')
    await user.type(newInput, 'NewPass12345')
    await user.type(confirmInput, 'NewPass12345')
    await user.click(screen.getByRole('button', { name: '确认修改' }))

    await waitFor(() => {
      expect(onOpenChange).toHaveBeenCalledWith(false)
    })
    expect(onPasswordChanged).not.toHaveBeenCalled()
    expect(currentInput).toHaveValue('')
    expect(newInput).toHaveValue('')
    expect(confirmInput).toHaveValue('')
  })

  it('连续同步提交仅发起一次 changePassword 请求，关闭弹窗后重新打开全部密码字段已清空', async () => {
    const user = userEvent.setup()
    const deferred = createDeferred<void>()
    const onPasswordChanged = vi.fn()
    const { services, changePassword } = createDialogMockServices(
      () => deferred.promise,
    )

    function ControlledHarness() {
      const [open, setOpen] = React.useState(true)
      return (
        <>
          <button type="button" onClick={() => setOpen(true)}>
            重新打开弹窗
          </button>
          <ChangePasswordDialog
            open={open}
            onOpenChange={setOpen}
            onPasswordChanged={onPasswordChanged}
          />
        </>
      )
    }

    render(
      <ConsoleServicesProvider value={services}>
        <ControlledHarness />
      </ConsoleServicesProvider>,
    )

    // 先输入密码然后点取消关闭，重新打开确认全部输入已清空
    await user.type(screen.getByLabelText('当前管理员密码'), 'DraftCurrent1')
    await user.type(screen.getByLabelText('新管理员密码'), 'DraftNewPass9')
    await user.type(screen.getByLabelText('确认新密码'), 'DraftNewPass9')
    await user.click(screen.getByRole('button', { name: '取消' }))

    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    await user.click(screen.getByRole('button', { name: '重新打开弹窗' }))
    const currentInput = await screen.findByLabelText('当前管理员密码')
    expect(currentInput).toHaveValue('')
    expect(screen.getByLabelText('新管理员密码')).toHaveValue('')
    expect(screen.getByLabelText('确认新密码')).toHaveValue('')

    // 连续同步提交仅发起一次请求
    await user.type(currentInput, 'OldPass123')
    await user.type(screen.getByLabelText('新管理员密码'), 'FinalPass999')
    await user.type(screen.getByLabelText('确认新密码'), 'FinalPass999')

    const form = currentInput.closest('form')!
    fireEvent.submit(form)
    fireEvent.submit(form)

    await waitFor(() => {
      expect(changePassword).toHaveBeenCalledTimes(1)
    })
    expect(
      screen.getByRole('button', { name: '正在更新密码...' }),
    ).toBeDisabled()

    deferred.resolve()
    await waitFor(() => {
      expect(onPasswordChanged).toHaveBeenCalledTimes(1)
    })
  })
})

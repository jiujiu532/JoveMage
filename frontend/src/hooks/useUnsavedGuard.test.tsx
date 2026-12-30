import * as React from 'react'
import {
  Link,
  Outlet,
  RouterProvider,
  createBrowserHistory,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  redirect,
  useNavigate,
  type AnyRouter,
} from '@tanstack/react-router'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import {
  buildUnsavedConfirmDialogProps,
  isForcedNavigationBypassActive,
  runWithForcedNavigationBypass,
  useUnsavedGuard,
  type UseUnsavedGuardOptions,
  type UseUnsavedGuardResult,
} from './useUnsavedGuard'

function createDeferred<T = void>() {
  let resolve!: (value: T | PromiseLike<T>) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function createPageShowEvent(persisted: boolean): Event {
  const event = new Event('pageshow')
  Object.defineProperty(event, 'persisted', {
    value: persisted,
    configurable: true,
  })
  return event
}

function renderTestRouter(router: AnyRouter) {
  return render(<RouterProvider router={router as never} />)
}

describe('useUnsavedGuard', () => {
  it('脏态站内跳转阻断：取消保留草稿停原路由，确认后仅在目标路由真正解析后触发 onDiscard', async () => {
    const user = userEvent.setup()
    const onDiscard = vi.fn()
    const delayedGate = createDeferred<void>()
    let draftSnapshot = 'initial'

    function EditorPage() {
      const [draft, setDraft] = React.useState('initial')
      const isDirty = draft !== 'initial'

      const guard = useUnsavedGuard({
        active: isDirty,
        onDiscard: () => {
          onDiscard(draftSnapshot)
          draftSnapshot = ''
          setDraft('initial')
        },
        dialog: {
          title: '离开密钥编辑？',
          description: '当前密钥草稿尚未保存，离开后将丢失。',
          confirmLabel: '放弃草稿并离开',
          cancelLabel: '留在当前页',
        },
      })

      return (
        <div>
          <h1 id="console-page-heading" tabIndex={-1}>
            编辑页
          </h1>
          <label htmlFor="draft-input">草稿内容</label>
          <input
            id="draft-input"
            value={draft}
            onChange={(e) => {
              draftSnapshot = e.target.value
              setDraft(e.target.value)
            }}
          />
          <Link to={'/other' as never}>前往其他页</Link>
          <Link to={'/delayed' as never}>前往延迟页</Link>
          <Link to={'/bounce' as never}>前往回弹页</Link>
          <ConfirmActionDialog {...guard.dialogProps} />
        </div>
      )
    }

    const rootRoute = createRootRoute({
      component: () => <Outlet />,
    })
    const editorRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/editor',
      component: EditorPage,
    })
    const otherRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/other',
      component: () => <div>已到达其他页</div>,
    })
    const delayedRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/delayed',
      beforeLoad: async () => {
        await delayedGate.promise
      },
      component: () => <div>已到达延迟页</div>,
    })
    const bounceRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/bounce',
      beforeLoad: () => {
        throw redirect({ to: '/editor' as never })
      },
      component: () => <div>不会渲染</div>,
    })

    const routeTree = rootRoute.addChildren([
      editorRoute,
      otherRoute,
      delayedRoute,
      bounceRoute,
    ])
    const history = createMemoryHistory({ initialEntries: ['/editor'] })
    const router = createRouter({
      routeTree,
      history,
      defaultPreload: false,
    })

    renderTestRouter(router)

    const input = await screen.findByLabelText('草稿内容')
    await user.clear(input)
    await user.type(input, 'unsaved-secret-draft')
    expect(input).toHaveValue('unsaved-secret-draft')

    // 1. 脏态点击站内跳转 → 触发确认弹窗 → 点击取消保留草稿且停留在 /editor
    await user.click(screen.getByRole('link', { name: '前往其他页' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('离开密钥编辑？')).toBeInTheDocument()

    await user.click(within(dialog).getByRole('button', { name: '留在当前页' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(router.state.location.pathname).toBe('/editor')
    expect(screen.getByLabelText('草稿内容')).toHaveValue('unsaved-secret-draft')
    expect(onDiscard).not.toHaveBeenCalled()

    // 2. 跳转目标重定向回原地址（位置未变）：确认放行但不触发 onDiscard，草稿保持原样
    await user.click(screen.getByRole('link', { name: '前往回弹页' }))
    const bounceDialog = await screen.findByRole('dialog')
    await user.click(
      within(bounceDialog).getByRole('button', { name: '放弃草稿并离开' }),
    )
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    await act(async () => {
      await Promise.resolve()
    })
    expect(router.state.location.pathname).toBe('/editor')
    expect(screen.getByLabelText('草稿内容')).toHaveValue('unsaved-secret-draft')
    expect(onDiscard).not.toHaveBeenCalled()

    // 3. 跳转到延迟路由：点确认后、目标路由完成前绝不提前丢弃草稿；路由真正落定后才触发 onDiscard
    await user.click(screen.getByRole('link', { name: '前往延迟页' }))
    const delayedDialog = await screen.findByRole('dialog')
    await user.click(
      within(delayedDialog).getByRole('button', { name: '放弃草稿并离开' }),
    )
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    // beforeLoad 尚未完成，草稿不得提前被销毁
    expect(onDiscard).not.toHaveBeenCalled()
    expect(draftSnapshot).toBe('unsaved-secret-draft')

    // 放行延迟路由 → 目标页渲染且 onResolved 落地 → 仅触发一次 onDiscard
    await act(async () => {
      delayedGate.resolve()
      await Promise.resolve()
    })
    expect(await screen.findByText('已到达延迟页')).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/delayed')
    expect(onDiscard).toHaveBeenCalledTimes(1)
    expect(onDiscard).toHaveBeenCalledWith('unsaved-secret-draft')
  })

  it('真实浏览器历史回退（popstate / history.back）阻断：取消停留原页保稿，确认后回到上一页', async () => {
    const user = userEvent.setup()
    const onDiscard = vi.fn()
    const originalHref =
      window.location.pathname + window.location.search + window.location.hash

    window.history.replaceState(null, '', '/list')
    const history = createBrowserHistory()
    const addSpy = vi.spyOn(window, 'addEventListener')

    try {
      function BackEditorPage() {
        const [draft, setDraft] = React.useState('dirty-proxy-draft')
        const guard = useUnsavedGuard({
          active: draft.length > 0,
          onDiscard: () => {
            onDiscard()
            setDraft('')
          },
        })

        return (
          <div>
            <div data-testid="back-draft">{draft}</div>
            <ConfirmActionDialog {...guard.dialogProps} />
          </div>
        )
      }

      const rootRoute = createRootRoute({ component: () => <Outlet /> })
      const listRoute = createRoute({
        getParentRoute: () => rootRoute,
        path: '/list',
        component: () => (
          <div>
            <span>列表页</span>
            <Link to={'/detail' as never}>进入详情编辑</Link>
          </div>
        ),
      })
      const detailRoute = createRoute({
        getParentRoute: () => rootRoute,
        path: '/detail',
        component: BackEditorPage,
      })

      const router = createRouter({
        routeTree: rootRoute.addChildren([listRoute, detailRoute]),
        history,
        defaultPreload: false,
      })

      renderTestRouter(router)

      // 先从 /list 正常进入 /detail 建立浏览器历史栈
      await user.click(await screen.findByRole('link', { name: '进入详情编辑' }))
      expect(await screen.findByTestId('back-draft')).toHaveTextContent(
        'dirty-proxy-draft',
      )
      await waitFor(() => {
        expect(window.location.pathname).toBe('/detail')
      })
      // useBlocker(enableBeforeUnload: false) 下仅由守卫挂载单一 window beforeunload 监听，避免浏览器历史双份监听
      expect(
        addSpy.mock.calls.filter(([type]) => type === 'beforeunload'),
      ).toHaveLength(1)

      // 触发真实浏览器后退 → popstate 被 useBlocker 拦截
      act(() => {
        history.back()
      })
      const dialog = await screen.findByRole('dialog')
      await user.click(within(dialog).getByRole('button', { name: '继续编辑' }))

      await waitFor(() => {
        expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      })
      await waitFor(() => {
        expect(router.state.location.pathname).toBe('/detail')
      })
      expect(screen.getByTestId('back-draft')).toHaveTextContent(
        'dirty-proxy-draft',
      )
      expect(onDiscard).not.toHaveBeenCalled()

      // 再次触发浏览器后退并确认 → 成功回到 /list 并触发一次 onDiscard
      act(() => {
        history.back()
      })
      const confirmDialog = await screen.findByRole('dialog')
      await user.click(
        within(confirmDialog).getByRole('button', { name: '放弃并继续' }),
      )

      expect(await screen.findByText('列表页')).toBeInTheDocument()
      expect(router.state.location.pathname).toBe('/list')
      expect(onDiscard).toHaveBeenCalledTimes(1)
    } finally {
      addSpy.mockRestore()
      history.destroy()
      window.history.replaceState(null, '', originalHref || '/')
    }
  })

  it('重定向链路（beforeLoad redirect 与父布局跨子路由重定向）只弹窗一次，不二次询问', async () => {
    const user = userEvent.setup()
    const onDiscard = vi.fn()
    let dialogOpenCount = 0

    function SettingsLayout() {
      const [dirty, setDirty] = React.useState(true)
      const guard = useUnsavedGuard({
        active: dirty,
        onDiscard: () => {
          onDiscard()
          setDirty(false)
        },
      })

      const prevOpenRef = React.useRef(false)
      React.useEffect(() => {
        if (guard.isBlocked && !prevOpenRef.current) {
          dialogOpenCount += 1
        }
        prevOpenRef.current = guard.isBlocked
      }, [guard.isBlocked])

      return (
        <div>
          <span data-testid="layout-dirty">{String(dirty)}</span>
          <Link to={'/settings/alias' as never}>跳转重定向栏目</Link>
          <Outlet />
          <ConfirmActionDialog {...guard.dialogProps} />
        </div>
      )
    }

    const rootRoute = createRootRoute({ component: () => <Outlet /> })
    const settingsRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/settings',
      component: SettingsLayout,
    })
    const generalRoute = createRoute({
      getParentRoute: () => settingsRoute,
      path: '/general',
      component: () => <div>常规设置</div>,
    })
    const aliasRoute = createRoute({
      getParentRoute: () => settingsRoute,
      path: '/alias',
      beforeLoad: () => {
        throw redirect({ to: '/settings/security' as never })
      },
      component: () => <div>别名</div>,
    })
    const securityRoute = createRoute({
      getParentRoute: () => settingsRoute,
      path: '/security',
      component: () => <div>安全与访问控制</div>,
    })

    const router = createRouter({
      routeTree: rootRoute.addChildren([
        settingsRoute.addChildren([generalRoute, aliasRoute, securityRoute]),
      ]),
      history: createMemoryHistory({ initialEntries: ['/settings/general'] }),
      defaultPreload: false,
    })

    renderTestRouter(router)
    expect(await screen.findByText('常规设置')).toBeInTheDocument()

    await user.click(screen.getByRole('link', { name: '跳转重定向栏目' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialogOpenCount).toBe(1)

    await user.click(within(dialog).getByRole('button', { name: '放弃并继续' }))

    expect(await screen.findByText('安全与访问控制')).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/settings/security')
    expect(dialogOpenCount).toBe(1)
    expect(onDiscard).toHaveBeenCalledTimes(1)
    expect(screen.getByTestId('layout-dirty')).toHaveTextContent('false')
  })

  it('父布局下子路由组件级命令式重定向也只弹窗一次，不二次询问', async () => {
    const user = userEvent.setup()
    const onDiscard = vi.fn()
    let dialogOpenCount = 0

    function ImperativeRedirectChild() {
      const navigate = useNavigate()
      React.useEffect(() => {
        void navigate({ to: '/settings/security' as never, replace: true })
      }, [navigate])
      return <div>跳转中</div>
    }

    function SettingsLayout() {
      const [dirty, setDirty] = React.useState(true)
      const guard = useUnsavedGuard({
        active: dirty,
        onDiscard: () => {
          onDiscard()
          setDirty(false)
        },
      })

      const prevOpenRef = React.useRef(false)
      React.useEffect(() => {
        if (guard.isBlocked && !prevOpenRef.current) {
          dialogOpenCount += 1
        }
        prevOpenRef.current = guard.isBlocked
      }, [guard.isBlocked])

      return (
        <div>
          <Link to={'/settings/legacy' as never}>进入旧栏目</Link>
          <Outlet />
          <ConfirmActionDialog {...guard.dialogProps} />
        </div>
      )
    }

    const rootRoute = createRootRoute({ component: () => <Outlet /> })
    const settingsRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/settings',
      component: SettingsLayout,
    })
    const generalRoute = createRoute({
      getParentRoute: () => settingsRoute,
      path: '/general',
      component: () => <div>常规设置</div>,
    })
    const legacyRoute = createRoute({
      getParentRoute: () => settingsRoute,
      path: '/legacy',
      component: ImperativeRedirectChild,
    })
    const securityRoute = createRoute({
      getParentRoute: () => settingsRoute,
      path: '/security',
      component: () => <div>安全与访问控制</div>,
    })

    const router = createRouter({
      routeTree: rootRoute.addChildren([
        settingsRoute.addChildren([generalRoute, legacyRoute, securityRoute]),
      ]),
      history: createMemoryHistory({ initialEntries: ['/settings/general'] }),
      defaultPreload: false,
    })

    renderTestRouter(router)
    expect(await screen.findByText('常规设置')).toBeInTheDocument()

    await user.click(screen.getByRole('link', { name: '进入旧栏目' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialogOpenCount).toBe(1)

    await user.click(within(dialog).getByRole('button', { name: '放弃并继续' }))

    expect(await screen.findByText('安全与访问控制')).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/settings/security')
    expect(dialogOpenCount).toBe(1)
    expect(onDiscard).toHaveBeenCalledTimes(1)
  })

  it('同路径查询参数变化默认受保护，runWithoutGuard 内部校正导航旁路放行且不丢草稿', async () => {
    const user = userEvent.setup()
    const onDiscard = vi.fn()

    function KeysLikePage() {
      const navigate = useNavigate()
      const [dirty, setDirty] = React.useState(true)
      const guard = useUnsavedGuard({
        active: dirty,
        onDiscard: () => {
          onDiscard()
          setDirty(false)
        },
      })

      return (
        <div>
          <span data-testid="keys-dirty">{String(dirty)}</span>
          <button
            type="button"
            onClick={() => {
              void navigate({ to: '/keys' as never, search: { page: 1 } as never })
            }}
          >
            切到第1页
          </button>
          <button
            type="button"
            onClick={() => {
              void guard.runWithoutGuard(() =>
                navigate({
                  to: '/keys' as never,
                  search: { page: 1 } as never,
                  replace: true,
                }),
              )
            }}
          >
            内部回正页码
          </button>
          <ConfirmActionDialog {...guard.dialogProps} />
        </div>
      )
    }

    const rootRoute = createRootRoute({ component: () => <Outlet /> })
    const keysRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/keys',
      component: KeysLikePage,
    })

    const router = createRouter({
      routeTree: rootRoute.addChildren([keysRoute]),
      history: createMemoryHistory({ initialEntries: ['/keys?page=2'] }),
      defaultPreload: false,
    })

    renderTestRouter(router)
    expect(await screen.findByTestId('keys-dirty')).toHaveTextContent('true')

    // 1. 普通查询变化触发拦截，取消保留 ?page=2 与脏态
    await user.click(screen.getByRole('button', { name: '切到第1页' }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: '继续编辑' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(router.state.location.searchStr).toBe('?page=2')
    expect(onDiscard).not.toHaveBeenCalled()

    // 2. runWithoutGuard 旁路放行，不弹窗且保留草稿脏态
    await user.click(screen.getByRole('button', { name: '内部回正页码' }))
    await waitFor(() => {
      expect(router.state.location.searchStr).toBe('?page=1')
    })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByTestId('keys-dirty')).toHaveTextContent('true')
    expect(onDiscard).not.toHaveBeenCalled()
  })

  it('bypass=true 与 runWithForcedNavigationBypass（模拟 401/登出）跳过拦截并立即撤除已开确认态', async () => {
    const user = userEvent.setup()
    const onForcedBypass = vi.fn()
    let setBypassExternal!: React.Dispatch<React.SetStateAction<boolean>>

    function ProtectedEditor() {
      const [bypass, setBypass] = React.useState(false)
      setBypassExternal = setBypass

      const guard = useUnsavedGuard({
        active: true,
        bypass,
        onForcedBypass,
      })

      return (
        <div>
          <span>受保护编辑页</span>
          <Link to={'/other' as never}>前往其他页</Link>
          <Link to={'/login' as never}>前往登录页</Link>
          <ConfirmActionDialog {...guard.dialogProps} />
        </div>
      )
    }

    const rootRoute = createRootRoute({ component: () => <Outlet /> })
    const editorRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/editor',
      component: ProtectedEditor,
    })
    const otherRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/other',
      component: () => <div>其他页</div>,
    })
    const loginRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/login',
      component: () => <div>管理员登录页</div>,
    })

    const router = createRouter({
      routeTree: rootRoute.addChildren([editorRoute, otherRoute, loginRoute]),
      history: createMemoryHistory({ initialEntries: ['/editor'] }),
      defaultPreload: false,
    })

    renderTestRouter(router)
    expect(await screen.findByText('受保护编辑页')).toBeInTheDocument()

    // 场景 A：已弹出确认框等待用户响应时，发生 401 → bypass=true 立刻撤除弹窗并放行跳登录
    await user.click(screen.getByRole('link', { name: '前往其他页' }))
    expect(await screen.findByRole('dialog')).toBeInTheDocument()

    act(() => {
      setBypassExternal(true)
    })
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(onForcedBypass).toHaveBeenCalledTimes(1)

    await user.click(screen.getByRole('link', { name: '前往登录页' }))
    expect(await screen.findByText('管理员登录页')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    // 场景 B：重新进入编辑页（bypass=false），通过 runWithForcedNavigationBypass 同步强制旁路
    await act(async () => {
      await router.navigate({ to: '/editor' as never })
    })
    expect(await screen.findByText('受保护编辑页')).toBeInTheDocument()

    await user.click(screen.getByRole('link', { name: '前往其他页' }))
    expect(await screen.findByRole('dialog')).toBeInTheDocument()

    await act(async () => {
      await runWithForcedNavigationBypass(async () => {
        expect(isForcedNavigationBypassActive()).toBe(true)
        await router.navigate({ to: '/login' as never, replace: true })
      })
    })
    expect(isForcedNavigationBypassActive()).toBe(false)
    expect(await screen.findByText('管理员登录页')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('shouldBypass 同步回调在外部会话瞬时失效时立即跳过路由、beforeunload 与站内动作拦截', async () => {
    const onAction = vi.fn()
    let sessionAlive = true
    let guardRef!: UseUnsavedGuardResult

    function SyncBypassEditor() {
      const guard = useUnsavedGuard({
        active: true,
        shouldBypass: () => !sessionAlive,
      })
      React.useEffect(() => {
        guardRef = guard
      })
      return (
        <div>
          <span>同步旁路编辑页</span>
          <ConfirmActionDialog {...guard.dialogProps} />
        </div>
      )
    }

    const rootRoute = createRootRoute({ component: () => <Outlet /> })
    const editorRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/editor',
      component: SyncBypassEditor,
    })
    const loginRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/login',
      component: () => <div>已跳登录页</div>,
    })

    const router = createRouter({
      routeTree: rootRoute.addChildren([editorRoute, loginRoute]),
      history: createMemoryHistory({ initialEntries: ['/editor'] }),
      defaultPreload: false,
    })

    renderTestRouter(router)
    expect(await screen.findByText('同步旁路编辑页')).toBeInTheDocument()

    // 模拟外部 store 在同一事件循环内同步失效（未触发重渲染）
    sessionAlive = false

    const unloadEvent = new Event('beforeunload', { cancelable: true })
    window.dispatchEvent(unloadEvent)
    expect(unloadEvent.defaultPrevented).toBe(false)

    expect(guardRef.requestGuardedAction(onAction)).toBe(true)
    expect(onAction).toHaveBeenCalledTimes(1)

    await act(async () => {
      await router.navigate({ to: '/login' as never, replace: true })
    })
    expect(await screen.findByText('已跳登录页')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('active=false 不阻断路由且不挂 beforeunload；active=true 启用 beforeunload；切回非脏态或 bypass/卸载即解绑', async () => {
    const addSpy = vi.spyOn(window, 'addEventListener')
    const removeSpy = vi.spyOn(window, 'removeEventListener')
    let setGuardState!: React.Dispatch<
      React.SetStateAction<{ active: boolean; bypass: boolean }>
    >

    function FormPage() {
      const [state, setState] = React.useState({ active: false, bypass: false })
      setGuardState = setState

      useUnsavedGuard({
        active: state.active,
        bypass: state.bypass,
      })

      return (
        <div>
          <span>表单页</span>
          <Link to={'/next' as never}>前往下一页</Link>
        </div>
      )
    }

    const rootRoute = createRootRoute({ component: () => <Outlet /> })
    const formRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/form',
      component: FormPage,
    })
    const nextRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/next',
      component: () => <div>下一页</div>,
    })

    const router = createRouter({
      routeTree: rootRoute.addChildren([formRoute, nextRoute]),
      history: createMemoryHistory({ initialEntries: ['/form'] }),
      defaultPreload: false,
    })

    const { unmount } = renderTestRouter(router)
    expect(await screen.findByText('表单页')).toBeInTheDocument()

    const countBeforeUnloadAdds = () =>
      addSpy.mock.calls.filter(([type]) => type === 'beforeunload').length
    const countBeforeUnloadRemoves = () =>
      removeSpy.mock.calls.filter(([type]) => type === 'beforeunload').length

    // 1. active=false：绝不挂载 beforeunload，且派发事件不被拦截
    expect(countBeforeUnloadAdds()).toBe(0)
    const cleanEvent = new Event('beforeunload', { cancelable: true })
    window.dispatchEvent(cleanEvent)
    expect(cleanEvent.defaultPrevented).toBe(false)

    // 2. active=true：挂载 beforeunload，派发事件被 preventDefault 拦截
    act(() => {
      setGuardState({ active: true, bypass: false })
    })
    expect(countBeforeUnloadAdds()).toBe(1)
    const dirtyEvent = new Event('beforeunload', { cancelable: true })
    window.dispatchEvent(dirtyEvent)
    expect(dirtyEvent.defaultPrevented).toBe(true)

    // 3. bypass=true：立即解绑 beforeunload，不再拦截
    act(() => {
      setGuardState({ active: true, bypass: true })
    })
    expect(countBeforeUnloadRemoves()).toBe(1)
    const bypassedEvent = new Event('beforeunload', { cancelable: true })
    window.dispatchEvent(bypassedEvent)
    expect(bypassedEvent.defaultPrevented).toBe(false)

    // 4. 恢复脏态后再次切回 active=false：直接放行站内跳转且无监听残留
    act(() => {
      setGuardState({ active: true, bypass: false })
    })
    expect(countBeforeUnloadAdds()).toBe(2)

    act(() => {
      setGuardState({ active: false, bypass: false })
    })
    expect(countBeforeUnloadRemoves()).toBe(2)

    await act(async () => {
      await router.navigate({ to: '/next' as never })
    })
    expect(await screen.findByText('下一页')).toBeInTheDocument()

    // 5. 脏态直接卸载也彻底清理监听器
    await act(async () => {
      await router.navigate({ to: '/form' as never })
    })
    expect(await screen.findByText('表单页')).toBeInTheDocument()
    act(() => {
      setGuardState({ active: true, bypass: false })
    })
    expect(countBeforeUnloadAdds()).toBe(3)

    unmount()
    expect(countBeforeUnloadRemoves()).toBe(3)

    addSpy.mockRestore()
    removeSpy.mockRestore()
  })

  it('requestGuardedAction 在脏态复用同一确认态（取消保稿、确认执行），干净态直通且不与路由阻断叠加', async () => {
    const user = userEvent.setup()
    const onSwitchExecuted = vi.fn()
    const onCloseDrawerExecuted = vi.fn()
    let latestGuard!: UseUnsavedGuardResult

    function DrawerEditorPage() {
      const navigate = useNavigate()
      const [selectedId, setSelectedId] = React.useState('key-a')
      const [drawerOpen, setDrawerOpen] = React.useState(true)
      const [draft, setDraft] = React.useState('edited-key-a')
      const isDirty = draft !== ''

      const guard = useUnsavedGuard({
        active: isDirty,
        dialog: {
          title: '未保存的更改',
          description: '离开或切换将丢弃当前草稿。',
        },
      })
      React.useEffect(() => {
        latestGuard = guard
      })

      return (
        <div>
          <span data-testid="selected-id">{selectedId}</span>
          <span data-testid="drawer-open">{String(drawerOpen)}</span>
          <span data-testid="draft-value">{draft}</span>
          <button
            type="button"
            onClick={() => {
              guard.requestGuardedAction(
                () => {
                  onSwitchExecuted('key-b')
                  setSelectedId('key-b')
                  setDraft('')
                },
                {
                  title: '切换编辑对象？',
                  description: '当前密钥草稿尚未保存，切换至 key-b 将丢失。',
                  warningNote: '已填写的 IP 名单不会被自动保存。',
                },
              )
            }}
          >
            切换到 key-b
          </button>
          <button
            type="button"
            onClick={() => {
              guard.requestGuardedAction(() => {
                onCloseDrawerExecuted()
                setDrawerOpen(false)
                setDraft('')
                // 验证动作内部同步触发同源导航时不会叠加二次确认弹窗
                void navigate({ to: '/keys' as never, search: { page: 1 } as never })
              })
            }}
          >
            关闭抽屉并刷新
          </button>
          <Link to={'/other' as never}>前往其他页</Link>
          <ConfirmActionDialog
            {...buildUnsavedConfirmDialogProps(guard)}
          />
        </div>
      )
    }

    const rootRoute = createRootRoute({ component: () => <Outlet /> })
    const keysRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/keys',
      component: DrawerEditorPage,
    })
    const otherRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/other',
      component: () => <div>其他页</div>,
    })

    const router = createRouter({
      routeTree: rootRoute.addChildren([keysRoute, otherRoute]),
      history: createMemoryHistory({ initialEntries: ['/keys?page=2'] }),
      defaultPreload: false,
    })

    renderTestRouter(router)
    expect(await screen.findByTestId('selected-id')).toHaveTextContent('key-a')

    // 1. 脏态点击切换对象 → 挂起动作并打开同一确认弹窗（支持场景覆写文案）
    await user.click(screen.getByRole('button', { name: '切换到 key-b' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('切换编辑对象？')).toBeInTheDocument()
    expect(
      within(dialog).getByText('已填写的 IP 名单不会被自动保存。'),
    ).toBeInTheDocument()
    expect(latestGuard.blockSource).toBe('action')
    expect(latestGuard.hasPendingAction).toBe(true)

    // 点击取消 → 保留草稿与原对象，动作不执行
    await user.click(within(dialog).getByRole('button', { name: '继续编辑' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(onSwitchExecuted).not.toHaveBeenCalled()
    expect(screen.getByTestId('selected-id')).toHaveTextContent('key-a')
    expect(screen.getByTestId('draft-value')).toHaveTextContent('edited-key-a')

    // 2. 若已存在路由阻断确认态，requestGuardedAction 不叠加也不覆盖路由确认态
    await user.click(screen.getByRole('link', { name: '前往其他页' }))
    const routeDialog = await screen.findByRole('dialog')
    expect(latestGuard.blockSource).toBe('route')
    const stackedResult = latestGuard.requestGuardedAction(onSwitchExecuted)
    expect(stackedResult).toBe(false)
    expect(onSwitchExecuted).not.toHaveBeenCalled()
    expect(latestGuard.blockSource).toBe('route')

    await user.click(within(routeDialog).getByRole('button', { name: '继续编辑' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    // 3. 脏态点击关闭抽屉并同步导航 → 点确认执行一次，且同步导航不二次弹窗
    await user.click(screen.getByRole('button', { name: '关闭抽屉并刷新' }))
    const closeDialog = await screen.findByRole('dialog')
    await user.click(within(closeDialog).getByRole('button', { name: '放弃并继续' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(onCloseDrawerExecuted).toHaveBeenCalledTimes(1)
    expect(screen.getByTestId('drawer-open')).toHaveTextContent('false')
    expect(router.state.location.searchStr).toBe('?page=1')

    // 4. 干净态调用 requestGuardedAction → 立即执行不弹窗
    await user.click(screen.getByRole('button', { name: '切换到 key-b' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(onSwitchExecuted).toHaveBeenCalledTimes(1)
    expect(onSwitchExecuted).toHaveBeenCalledWith('key-b')
    expect(screen.getByTestId('selected-id')).toHaveTextContent('key-b')
  })

  it('pagehide 触发 onPageHide 清理回调；pageshow 仅在 persisted=true 时触发 onBFCacheRestore', async () => {
    const onPageHide = vi.fn()
    const onBFCacheRestore = vi.fn()

    function SecretModalPage({
      callbacks,
    }: {
      callbacks: Pick<UseUnsavedGuardOptions, 'onPageHide' | 'onBFCacheRestore'>
    }) {
      const [secret, setSecret] = React.useState('sk-ephemeral-only-once')
      const guard = useUnsavedGuard({
        active: secret.length > 0,
        onPageHide: () => {
          setSecret('')
          callbacks.onPageHide?.()
        },
        onBFCacheRestore: () => {
          setSecret('')
          callbacks.onBFCacheRestore?.()
        },
      })

      return (
        <div>
          <span data-testid="secret-state">{secret || 'CLEARED'}</span>
          <ConfirmActionDialog {...guard.dialogProps} />
        </div>
      )
    }

    const rootRoute = createRootRoute({ component: () => <Outlet /> })
    const secretRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/secret',
      component: () => (
        <SecretModalPage callbacks={{ onPageHide, onBFCacheRestore }} />
      ),
    })

    const router = createRouter({
      routeTree: rootRoute.addChildren([secretRoute]),
      history: createMemoryHistory({ initialEntries: ['/secret'] }),
      defaultPreload: false,
    })

    const { unmount } = renderTestRouter(router)
    expect(await screen.findByTestId('secret-state')).toHaveTextContent(
      'sk-ephemeral-only-once',
    )

    // 1. 普通加载的 pageshow(persisted=false) 不得误触发 BFCache 回调
    act(() => {
      window.dispatchEvent(createPageShowEvent(false))
    })
    expect(onBFCacheRestore).not.toHaveBeenCalled()
    expect(screen.getByTestId('secret-state')).toHaveTextContent(
      'sk-ephemeral-only-once',
    )

    // 2. pagehide 立即触发敏感内存清理回调
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })
    expect(onPageHide).toHaveBeenCalledTimes(1)
    expect(screen.getByTestId('secret-state')).toHaveTextContent('CLEARED')

    // 3. pageshow(persisted=true) 触发 BFCache 恢复重核回调
    act(() => {
      window.dispatchEvent(createPageShowEvent(true))
    })
    expect(onBFCacheRestore).toHaveBeenCalledTimes(1)

    // 4. 卸载后彻底解绑监听
    unmount()
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
      window.dispatchEvent(createPageShowEvent(true))
    })
    expect(onPageHide).toHaveBeenCalledTimes(1)
    expect(onBFCacheRestore).toHaveBeenCalledTimes(1)
  })
})

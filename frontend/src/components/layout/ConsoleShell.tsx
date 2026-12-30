import * as React from 'react'
import {
  Activity,
  Check,
  ChevronRight,
  KeyRound,
  LayoutDashboard,
  LogOut,
  Menu,
  Monitor,
  Network,
  PanelLeftClose,
  PanelLeftOpen,
  UserRound,
  Users,
} from 'lucide-react'
import { BrandMark } from '@/components/ui/brand-mark'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
  DialogTrigger,
} from '@/components/ui/dialog'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { useConsoleServices } from '@/contracts/context'
import { ChangePasswordDialog } from '@/features/auth/ChangePasswordDialog'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useIsDrawerViewport, useIsMobileViewport } from '@/hooks/useMediaQuery'
import { useTheme } from '@/hooks/useTheme'
import {
  readSidebarCollapsedPreference,
  writeSidebarCollapsedPreference,
} from '@/lib/preferences'
import { getRouterBasePath } from '@/lib/routes'
import { cn } from '@/lib/utils'
import { ScenarioMenu } from './ScenarioMenu'
import { ThemeControl } from './ThemeControl'

export type ConsoleNavPath =
  | '/'
  | '/monitor'
  | '/accounts'
  | '/keys'
  | '/proxy'

export interface ConsoleShellProps {
  currentPath: ConsoleNavPath
  pageTitle: string
  onNavigate: (to: ConsoleNavPath) => void
  onLogout: () => void | Promise<void>
  onPasswordChanged?: () => void
  resolveHref?: (to: ConsoleNavPath) => string
  children: React.ReactNode
}

const NAV_ITEMS = [
  { to: '/', label: '概览', icon: LayoutDashboard },
  { to: '/monitor', label: '实时监控', icon: Activity },
  { to: '/accounts', label: '账号管理', icon: Users },
  { to: '/keys', label: 'API 密钥', icon: KeyRound },
  { to: '/proxy', label: '代理管理', icon: Network },
] as const

function defaultResolveHref(to: ConsoleNavPath): string {
  const basePath = getRouterBasePath()
  if (basePath === '/') return to
  return to === '/' ? `${basePath}/` : `${basePath}${to}`
}

function AdminMenu({
  versionLabel,
  onLogout,
  onPasswordChanged,
}: {
  versionLabel: string
  onLogout: ConsoleShellProps['onLogout']
  onPasswordChanged?: ConsoleShellProps['onPasswordChanged']
}) {
  const { auth } = useConsoleServices()
  const { mode, resolved, setMode } = useTheme()
  const [open, setOpen] = React.useState(false)
  const [passwordOpen, setPasswordOpen] = React.useState(false)
  const [loggingOut, setLoggingOut] = React.useState(false)
  const supportsPasswordChange = typeof auth.changePassword === 'function'
  const rowClass =
    'flex min-h-9 w-full cursor-pointer items-center gap-2 rounded-md px-2.5 text-[13px] transition-colors hover:bg-[var(--hover)] disabled:cursor-not-allowed disabled:opacity-50 pointer-coarse:min-h-10'

  const handleLogoutClick = async () => {
    if (loggingOut) return
    setLoggingOut(true)
    setOpen(false)
    try {
      await onLogout()
    } finally {
      setLoggingOut(false)
    }
  }

  return (
    <>
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger asChild>
          <button
            type="button"
            aria-label="管理员菜单"
            title="管理员菜单"
            className="grid size-[34px] cursor-pointer place-items-center rounded-lg transition-colors hover:bg-[var(--hover)] pointer-coarse:size-10"
          >
            <span className="grid size-7 place-items-center rounded-[7px] bg-[var(--primary-solid)] text-[var(--primary-solid-foreground)]">
              <UserRound className="size-4" aria-hidden="true" />
            </span>
          </button>
        </PopoverTrigger>
        <PopoverContent
          aria-label="管理员菜单"
          collisionPadding={12}
          className="console-scroll max-h-[var(--radix-popover-content-available-height)] w-48 max-w-[calc(100vw-24px)] overflow-y-auto p-1.5"
        >
          <div className="mb-1 flex items-center justify-between border-b px-2.5 py-2 text-[13px] font-semibold">
            管理员
            <span className="font-mono-tech rounded-full border px-1.5 py-0.5 text-[11px] font-normal text-[var(--muted-foreground)]">
              {versionLabel}
            </span>
          </div>
          <button
            type="button"
            aria-pressed={mode === 'system'}
            className={rowClass}
            onClick={() => {
              setMode(mode === 'system' ? resolved : 'system')
              setOpen(false)
            }}
          >
            <Monitor className="size-4" aria-hidden="true" />
            跟随系统
            {mode === 'system' && (
              <Check
                className="ml-auto size-4 text-[var(--primary)]"
                aria-hidden="true"
              />
            )}
          </button>
          {supportsPasswordChange && (
            <button
              type="button"
              className={rowClass}
              onClick={() => {
                setOpen(false)
                setPasswordOpen(true)
              }}
            >
              <KeyRound className="size-4" aria-hidden="true" />
              修改密码
            </button>
          )}
          <button
            type="button"
            disabled={loggingOut}
            className={rowClass}
            onClick={() => void handleLogoutClick()}
          >
            <LogOut className="size-4" aria-hidden="true" />
            {loggingOut ? '退出中…' : '退出登录'}
          </button>
        </PopoverContent>
      </Popover>

      {supportsPasswordChange && (
        <ChangePasswordDialog
          open={passwordOpen}
          onOpenChange={setPasswordOpen}
          onPasswordChanged={() => {
            setPasswordOpen(false)
            onPasswordChanged?.()
          }}
        />
      )}
    </>
  )
}

function PageCanvas({
  currentPath,
  pageTitle,
  children,
}: Pick<ConsoleShellProps, 'currentPath' | 'pageTitle' | 'children'>) {
  const mobile = useIsMobileViewport()
  const fixedList =
    (currentPath === '/accounts' || currentPath === '/keys') && !mobile
  const canvasRef = React.useRef<HTMLElement>(null)
  const contentRef = React.useRef<HTMLDivElement>(null)
  const [longPage, setLongPage] = React.useState(false)

  // 分别观察视口和自然高度正文，异步快照、折叠换行和窗口缩放都会改变屏数。
  React.useLayoutEffect(() => {
    const canvas = canvasRef.current
    const content = contentRef.current
    if (fixedList || !canvas || !content || typeof ResizeObserver === 'undefined')
      return
    const observer = new ResizeObserver(() => {
      setLongPage(canvas.scrollHeight > canvas.clientHeight * 1.6)
    })
    observer.observe(canvas)
    observer.observe(content)
    return () => observer.disconnect()
  }, [fixedList])

  return (
    <main
      ref={canvasRef}
      className={cn(
        'relative min-h-0 min-w-0 flex-1 border-t bg-[var(--canvas)] min-[961px]:rounded-tl-2xl min-[961px]:border-l',
        fixedList
          ? 'flex flex-col overflow-hidden'
          : 'scroll-pt-[58px] overflow-x-hidden overflow-y-auto overscroll-contain',
        !fixedList &&
          (longPage
            ? 'console-scroll'
            : '[scrollbar-width:none] [&::-webkit-scrollbar]:hidden'),
      )}
    >
      <div className="sticky top-0 z-20 min-h-[58px] shrink-0 bg-[var(--canvas)] px-4 pt-[18px] pb-3 sm:px-6">
        <h1
          id="console-page-heading"
          tabIndex={-1}
          className="truncate text-[19px] leading-tight font-semibold tracking-[-0.02em] outline-none"
        >
          {pageTitle}
        </h1>
      </div>
      <div
        ref={contentRef}
        className={cn(
          'min-w-0 px-4 sm:px-6',
          fixedList
            ? 'flex min-h-0 flex-1 flex-col overflow-hidden'
            : 'pt-2 pb-7',
        )}
      >
        {children}
      </div>
    </main>
  )
}

export function ConsoleShell({
  currentPath,
  pageTitle,
  onNavigate,
  onLogout,
  onPasswordChanged,
  resolveHref = defaultResolveHref,
  children,
}: ConsoleShellProps) {
  const session = useAuthSession()
  const isDrawerViewport = useIsDrawerViewport()
  const [desktopCollapsed, setDesktopCollapsed] = React.useState(
    readSidebarCollapsedPreference,
  )
  const [drawerOpen, setDrawerOpen] = React.useState(false)
  const collapsed = !isDrawerViewport && desktopCollapsed
  const toggleLabel = collapsed ? '展开侧栏' : '收起侧栏'
  const rawVersion = (session.version || __APP_VERSION__).replace(/^v/i, '')
  const versionLabel = `v${rawVersion}`

  // 拉宽后再缩回，抽屉仍应关闭，不改变桌面折叠偏好。
  React.useEffect(() => {
    if (!window.matchMedia) return
    const mql = window.matchMedia('(max-width: 960px)')
    const onViewportChange = () => {
      if (!mql.matches) setDrawerOpen(false)
    }
    mql.addEventListener('change', onViewportChange)
    return () => mql.removeEventListener('change', onViewportChange)
  }, [])

  const handleNavClick = (
    event: React.MouseEvent<HTMLAnchorElement>,
    to: ConsoleNavPath,
  ) => {
    if (
      event.button !== 0 ||
      event.metaKey ||
      event.ctrlKey ||
      event.shiftKey ||
      event.altKey
    )
      return
    event.preventDefault()
    if (isDrawerViewport) setDrawerOpen(false)
    onNavigate(to)
  }

  const navigation = (
    <nav
      aria-label={isDrawerViewport ? '移动导航' : '控制台导航'}
      className="console-scroll flex min-h-0 flex-1 flex-col gap-0.5 overflow-x-hidden overflow-y-auto px-3 py-2"
    >
      {NAV_ITEMS.map(({ to, label, icon: Icon }) => {
        const active = currentPath === to
        const link = (
          <a
            key={to}
            href={resolveHref(to)}
            aria-label={label}
            aria-current={active ? 'page' : undefined}
            onClick={(event) => handleNavClick(event, to)}
            className={cn(
              'relative flex h-9 shrink-0 items-center gap-2.5 rounded-[9px] text-sm transition-colors',
              collapsed ? 'w-9 justify-center' : 'px-2.5',
              isDrawerViewport && 'h-10',
              active
                ? 'bg-[var(--card)] font-semibold text-[var(--foreground)]'
                : 'text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
            )}
          >
            {active && (
              <span
                aria-hidden="true"
                className="absolute left-0 h-4 w-0.5 rounded-full bg-[var(--primary)]"
              />
            )}
            <Icon
              className={cn('size-4 shrink-0', active && 'text-[var(--primary-text)]')}
              aria-hidden="true"
            />
            {!collapsed && <span className="truncate">{label}</span>}
          </a>
        )
        return collapsed ? (
          <Tooltip key={to}>
            <TooltipTrigger asChild>{link}</TooltipTrigger>
            <TooltipContent side="right">{label}</TooltipContent>
          </Tooltip>
        ) : (
          link
        )
      })}
    </nav>
  )

  return (
    <div className="flex h-dvh w-full overflow-hidden bg-[var(--shell)] text-[var(--foreground)]">
      {!isDrawerViewport && (
        <aside
          aria-label="主导航"
          data-collapsed={collapsed}
          className={cn(
            'group/sidebar flex h-full shrink-0 flex-col overflow-hidden select-none motion-safe:transition-[width] motion-safe:duration-200',
            collapsed ? 'w-[60px]' : 'w-[228px]',
          )}
        >
          <div className="flex h-14 shrink-0 items-center justify-between gap-1.5 px-3">
            {!collapsed && (
              <a
                href={resolveHref('/')}
                onClick={(event) => handleNavClick(event, '/')}
                className="flex min-w-0 items-center gap-1.5 rounded-lg"
              >
                <BrandMark size={28} />
                <span className="truncate text-[17px] font-bold tracking-[-0.02em]">
                  JoveMage
                </span>
                <span className="font-mono-tech shrink-0 text-[11px] text-[var(--muted-foreground)]">
                  {versionLabel}
                </span>
              </a>
            )}
            <button
              type="button"
              aria-label={toggleLabel}
              title={toggleLabel}
              aria-expanded={!collapsed}
              onClick={() => {
                writeSidebarCollapsedPreference(!collapsed)
                setDesktopCollapsed(!collapsed)
              }}
              className={cn(
                'group/toggle relative grid shrink-0 cursor-pointer place-items-center rounded-lg text-[var(--muted-foreground)] transition-colors hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
                collapsed ? 'size-9' : 'size-[30px]',
              )}
            >
              {collapsed ? (
                <>
                  <BrandMark
                    size={28}
                    className="transition-opacity group-hover/sidebar:opacity-0 group-focus-visible/toggle:opacity-0"
                  />
                  <PanelLeftOpen
                    className="absolute size-4 opacity-0 transition-opacity group-hover/sidebar:opacity-100 group-focus-visible/toggle:opacity-100"
                    aria-hidden="true"
                  />
                </>
              ) : (
                <PanelLeftClose className="size-4" aria-hidden="true" />
              )}
            </button>
          </div>
          {navigation}
        </aside>
      )}
      <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
        <header className="flex h-14 shrink-0 items-center justify-between gap-2 pr-3 pl-1.5 sm:pr-4">
          <div className="flex min-w-0 items-center gap-2">
            {isDrawerViewport && (
              <Dialog open={drawerOpen} onOpenChange={setDrawerOpen}>
                <DialogTrigger asChild>
                  <button
                    type="button"
                    aria-label="打开导航菜单"
                    className="grid size-10 shrink-0 cursor-pointer place-items-center rounded-lg transition-colors hover:bg-[var(--hover)]"
                  >
                    <Menu className="size-[18px]" aria-hidden="true" />
                  </button>
                </DialogTrigger>
                <DialogContent side="left" className="p-0">
                  <div className="flex h-14 shrink-0 items-center gap-2 px-4 pr-12">
                    <BrandMark size={28} />
                    <DialogTitle className="truncate text-[17px] font-bold tracking-[-0.02em]">
                      JoveMage
                    </DialogTitle>
                    <span className="font-mono-tech shrink-0 text-[11px] text-[var(--muted-foreground)]">
                      {versionLabel}
                    </span>
                  </div>
                  <DialogDescription className="sr-only">
                    选择要访问的控制台页面
                  </DialogDescription>
                  {navigation}
                </DialogContent>
              </Dialog>
            )}
            <nav
              aria-label="面包屑"
              className="flex min-w-0 items-center gap-1.5 text-[13px]"
            >
              <a
                href={resolveHref('/')}
                onClick={(event) => handleNavClick(event, '/')}
                className="hidden shrink-0 rounded text-[var(--muted-foreground)] hover:text-[var(--foreground)] sm:inline"
              >
                JoveMage
              </a>
              <ChevronRight
                aria-hidden="true"
                className="hidden size-3.5 shrink-0 text-[var(--subtle-foreground)] sm:inline"
              />
              <span aria-current="page" className="truncate font-semibold">
                {pageTitle}
              </span>
            </nav>
          </div>
          <div className="flex shrink-0 items-center gap-1">
            <ScenarioMenu />
            <ThemeControl />
            <AdminMenu
              versionLabel={versionLabel}
              onLogout={onLogout}
              onPasswordChanged={onPasswordChanged}
            />
          </div>
        </header>
        <PageCanvas currentPath={currentPath} pageTitle={pageTitle}>
          {children}
        </PageCanvas>
      </div>
    </div>
  )
}

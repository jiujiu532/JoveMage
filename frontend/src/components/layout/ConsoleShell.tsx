import * as React from 'react'
import {
  Activity,
  Check,
  ChevronRight,
  FlaskConical,
  HelpCircle,
  Images,
  KeyRound,
  LayoutDashboard,
  LogOut,
  Menu,
  Monitor,
  Moon,
  Network,
  PanelLeftClose,
  PanelLeftOpen,
  ScrollText,
  Search,
  Sun,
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
import { FONT_PRESETS, setFontPreset, useFontPreset } from '@/lib/font'
import {
  readSidebarCollapsedPreference,
  writeSidebarCollapsedPreference,
  type ThemeMode,
} from '@/lib/preferences'
import { getRouterBasePath } from '@/lib/routes'
import { cn } from '@/lib/utils'
import { CommandPaletteDialog } from './CommandPaletteDialog'
import { ShortcutsHelpDialog } from './ShortcutsHelpDialog'
import { ThemeControl } from './ThemeControl'

export type ConsoleNavPath =
  | '/'
  | '/monitor'
  | '/accounts'
  | '/keys'
  | '/proxy'
  | '/logs'
  | '/logs/tasks'
  | '/gallery'
  | '/debug'

export type ConsoleShellCurrentPath = ConsoleNavPath

export interface ConsoleShellProps {
  currentPath: ConsoleShellCurrentPath
  pageTitle: string
  /** 多 Tab 页面专用吸顶页头右侧槽（仅放页面级 .dk-seg-page，严禁塞入普通按钮） */
  headerRight?: React.ReactNode
  onNavigate: (to: ConsoleNavPath) => void
  onLogout: () => void | Promise<void>
  onPasswordChanged?: () => void
  resolveHref?: (to: ConsoleNavPath) => string
  children: React.ReactNode
}

type SidebarNavPath = Exclude<ConsoleNavPath, '/logs/tasks'>

interface SidebarNavItem {
  readonly to: SidebarNavPath
  readonly label: string
  readonly icon: React.ComponentType<{ className?: string }>
}

interface SidebarNavGroup {
  readonly id: string
  readonly label: string
  readonly items: readonly SidebarNavItem[]
}

const NAV_GROUPS: readonly SidebarNavGroup[] = [
  {
    id: 'monitoring',
    label: '监控',
    items: [
      { to: '/', label: '概览', icon: LayoutDashboard },
      { to: '/monitor', label: '实时监控', icon: Activity },
    ],
  },
  {
    id: 'resources',
    label: '资源',
    items: [
      { to: '/accounts', label: '账号管理', icon: Users },
      { to: '/keys', label: 'API 密钥', icon: KeyRound },
      { to: '/proxy', label: '代理管理', icon: Network },
    ],
  },
  {
    id: 'operations',
    label: '运维',
    items: [
      { to: '/logs', label: '日志管理', icon: ScrollText },
      { to: '/gallery', label: '图片管理', icon: Images },
      { to: '/debug', label: '单图检测', icon: FlaskConical },
    ],
  },
] as const

const ALL_SIDEBAR_ITEMS: readonly SidebarNavItem[] = NAV_GROUPS.flatMap(
  (group) => group.items,
)

const THEME_OPTIONS: readonly {
  readonly mode: ThemeMode
  readonly label: string
  readonly icon: React.ComponentType<{ className?: string }>
}[] = [
  { mode: 'light', label: '浅色', icon: Sun },
  { mode: 'dark', label: '暗色', icon: Moon },
  { mode: 'system', label: '跟随系统', icon: Monitor },
] as const

function defaultResolveHref(to: ConsoleNavPath): string {
  const basePath = getRouterBasePath()
  if (basePath === '/') return to
  return to === '/' ? `${basePath}/` : `${basePath}${to}`
}

function isNavItemActive(
  currentPath: ConsoleShellCurrentPath,
  navTo: SidebarNavPath,
): boolean {
  if (currentPath === navTo) return true
  // `/logs/tasks` 属日志管理视图，侧栏高亮「日志管理」且不另增导航项
  if (navTo === '/logs' && currentPath === '/logs/tasks') return true
  return false
}

function isEditableElement(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  const tagName = target.tagName
  if (tagName === 'INPUT' || tagName === 'TEXTAREA' || tagName === 'SELECT') {
    return true
  }
  if (target.isContentEditable) return true
  return Boolean(
    target.closest('[contenteditable="true"], [contenteditable=""]'),
  )
}

function hasBlockingBusinessModal(): boolean {
  const modals = document.querySelectorAll(
    '[role="dialog"], [role="alertdialog"]',
  )
  for (const modal of modals) {
    const shellRole = modal.getAttribute('data-shell-dialog')
    if (shellRole !== 'shortcuts-help' && shellRole !== 'nav-drawer') {
      return true
    }
  }
  return false
}

function getButtonClickOrigin(event: React.MouseEvent<HTMLButtonElement>) {
  if (event.clientX !== 0 || event.clientY !== 0) {
    return { x: event.clientX, y: event.clientY }
  }
  const rect = event.currentTarget.getBoundingClientRect()
  return { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 }
}

function SidebarNav({
  currentPath,
  collapsed,
  isDrawerViewport,
  resolveHref,
  onNavClick,
}: {
  currentPath: ConsoleShellCurrentPath
  collapsed: boolean
  isDrawerViewport: boolean
  resolveHref: (to: ConsoleNavPath) => string
  onNavClick: (
    event: React.MouseEvent<HTMLAnchorElement>,
    to: SidebarNavPath,
  ) => void
}) {
  const trackRef = React.useRef<HTMLDivElement>(null)
  const pillRef = React.useRef<HTMLSpanElement>(null)
  const linkRefs = React.useRef<Map<SidebarNavPath, HTMLAnchorElement>>(
    new Map(),
  )
  const hasMeasuredRef = React.useRef(false)
  const prevActiveToRef = React.useRef<SidebarNavPath | null>(null)
  const prevCollapsedRef = React.useRef(collapsed)
  const lastMetricsRef = React.useRef<{ top: number; height: number } | null>(
    null,
  )

  const activeNavTo: SidebarNavPath | null =
    ALL_SIDEBAR_ITEMS.find((item) => isNavItemActive(currentPath, item.to))
      ?.to ?? null

  const syncPill = React.useCallback(
    (animate: boolean) => {
      const track = trackRef.current
      const pill = pillRef.current
      const activeLink = activeNavTo
        ? (linkRefs.current.get(activeNavTo) ?? null)
        : null

      if (!track || !pill || !activeLink) {
        lastMetricsRef.current = null
        if (track) delete track.dataset.ready
        if (pill) pill.style.opacity = '0'
        return
      }

      const height = activeLink.offsetHeight
      const top = activeLink.offsetTop

      // SSR / jsdom 无布局尺寸时自动退回静态激活态，保证断言可测
      if (height <= 0) {
        lastMetricsRef.current = null
        delete track.dataset.ready
        pill.style.opacity = '0'
        return
      }

      const isFirstMeasure = !hasMeasuredRef.current
      const shouldAnimate = animate && !isFirstMeasure

      lastMetricsRef.current = { top, height }
      pill.dataset.animate = shouldAnimate ? 'true' : 'false'
      pill.style.height = `${height}px`
      pill.style.transform = `translate3d(0, ${top}px, 0)`
      pill.style.opacity = '1'
      track.dataset.ready = 'true'
      hasMeasuredRef.current = true
    },
    [activeNavTo],
  )

  const syncPillRef = React.useRef(syncPill)
  const activeNavToRef = React.useRef(activeNavTo)

  React.useLayoutEffect(() => {
    syncPillRef.current = syncPill
    activeNavToRef.current = activeNavTo
    const routeChanged = prevActiveToRef.current !== activeNavTo
    const collapsedChanged = prevCollapsedRef.current !== collapsed
    prevActiveToRef.current = activeNavTo
    prevCollapsedRef.current = collapsed
    syncPill(routeChanged || collapsedChanged)
  }, [activeNavTo, collapsed, isDrawerViewport, syncPill])

  // 仅在容器/视图模式变化时挂载 ResizeObserver；跳过 observe() 首次初始回调，
  // 且仅当尺寸与激活项纵轴几何真实变化时无动画贴合，避免同帧覆写 data-animate="true"。
  React.useLayoutEffect(() => {
    const track = trackRef.current
    if (!track || typeof ResizeObserver === 'undefined') return
    const observedSizes = new WeakMap<Element, string>()
    const observer = new ResizeObserver((entries) => {
      let sizeChanged = entries.length === 0
      for (const entry of entries) {
        const { width, height } = entry.contentRect
        const nextSize = `${Math.round(width)}x${Math.round(height)}`
        const prevSize = observedSizes.get(entry.target)
        observedSizes.set(entry.target, nextSize)
        if (prevSize !== undefined && prevSize !== nextSize) {
          sizeChanged = true
        }
      }
      if (hasMeasuredRef.current && !sizeChanged) return

      const currentActive = activeNavToRef.current
      const activeLink = currentActive
        ? (linkRefs.current.get(currentActive) ?? null)
        : null
      const prevMetrics = lastMetricsRef.current
      if (
        hasMeasuredRef.current &&
        activeLink &&
        prevMetrics &&
        activeLink.offsetTop === prevMetrics.top &&
        activeLink.offsetHeight === prevMetrics.height
      ) {
        return
      }
      syncPillRef.current(false)
    })
    observer.observe(track)
    linkRefs.current.forEach((link) => observer.observe(link))
    return () => observer.disconnect()
  }, [isDrawerViewport])

  return (
    <nav
      aria-label={isDrawerViewport ? '移动导航' : '控制台导航'}
      className="console-scroll flex min-h-0 flex-1 flex-col overflow-x-hidden overflow-y-auto px-3 py-2"
    >
      <div
        ref={trackRef}
        className="group/navtrack relative flex flex-col gap-[14px]"
      >
        <span
          ref={pillRef}
          aria-hidden="true"
          data-animate="false"
          className="dk-nav-pill"
          style={{ opacity: 0 }}
        />
        {NAV_GROUPS.map((group) => (
          <div
            key={group.id}
            role="group"
            aria-label={group.label}
            className="flex flex-col"
          >
            {collapsed ? (
              <div
                aria-hidden="true"
                className="flex h-6 w-9 shrink-0 items-center justify-center"
              >
                <span className="h-px w-5 rounded-full bg-[var(--border)]" />
              </div>
            ) : (
              <div className="flex h-6 shrink-0 items-center px-2 text-[11.5px] font-semibold tracking-[0.02em] text-[var(--subtle-foreground)]">
                {group.label}
              </div>
            )}
            <div className="flex flex-col gap-0.5">
              {group.items.map(({ to, label, icon: Icon }) => {
                const active = activeNavTo === to
                const link = (
                  <a
                    key={to}
                    ref={(node) => {
                      if (node) {
                        linkRefs.current.set(to, node)
                      } else {
                        linkRefs.current.delete(to)
                      }
                    }}
                    href={resolveHref(to)}
                    aria-label={label}
                    aria-current={active ? 'page' : undefined}
                    onClick={(event) => onNavClick(event, to)}
                    className={cn(
                      'relative z-[1] flex h-9 shrink-0 items-center gap-2.5 rounded-[9px] text-sm transition-colors',
                      collapsed ? 'w-9 justify-center' : 'px-2.5',
                      isDrawerViewport && 'h-10',
                      active
                        ? 'bg-[var(--card)] font-semibold text-[var(--foreground)] group-data-[ready=true]/navtrack:bg-transparent'
                        : 'text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
                    )}
                  >
                    {active && !collapsed && (
                      <span
                        aria-hidden="true"
                        className="absolute left-0 h-4 w-[2.5px] rounded-full bg-[var(--primary)] group-data-[ready=true]/navtrack:hidden"
                      />
                    )}
                    <Icon
                      className={cn(
                        'size-4 shrink-0',
                        active && 'text-[var(--primary-text)]',
                      )}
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
            </div>
          </div>
        ))}
      </div>
    </nav>
  )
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
  const { mode, setMode } = useTheme()
  const fontPreset = useFontPreset()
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
          className="console-scroll max-h-[var(--radix-popover-content-available-height)] w-[280px] max-w-[calc(100vw-24px)] overflow-y-auto p-1.5"
        >
          <div className="flex items-center justify-between border-b border-[var(--border)] px-2.5 py-2 text-[13px] font-semibold">
            管理员
            <span className="font-mono-tech rounded-full border border-[var(--border)] px-1.5 py-0.5 text-[11px] font-normal text-[var(--muted-foreground)]">
              {versionLabel}
            </span>
          </div>

          <div className="px-1 pt-2 pb-1.5">
            <div className="px-1.5 pb-1.5 text-[11px] font-medium text-[var(--subtle-foreground)]">
              外观主题
            </div>
            <div
              role="group"
              aria-label="外观主题"
              className="grid grid-cols-3 gap-1"
            >
              {THEME_OPTIONS.map((opt) => {
                const active = mode === opt.mode
                const Icon = opt.icon
                return (
                  <button
                    key={opt.mode}
                    type="button"
                    aria-pressed={active}
                    onClick={(event) =>
                      setMode(opt.mode, getButtonClickOrigin(event))
                    }
                    className={cn(
                      'flex h-8 cursor-pointer items-center justify-center gap-1 rounded-[7px] border px-1.5 text-[12px] transition-colors',
                      active
                        ? 'border-[var(--primary-soft-border)] bg-[var(--primary-soft)] font-semibold text-[var(--primary-text)]'
                        : 'border-transparent text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
                    )}
                  >
                    <Icon className="size-3.5 shrink-0" aria-hidden="true" />
                    <span className="truncate">{opt.label}</span>
                  </button>
                )
              })}
            </div>
          </div>

          <div className="border-t border-[var(--border)] px-1 pt-2 pb-1.5">
            <div className="px-1.5 pb-1 text-[11px] font-medium text-[var(--subtle-foreground)]">
              排印字体
            </div>
            <div role="group" aria-label="排印字体" className="space-y-0.5">
              {FONT_PRESETS.map((preset) => {
                const active = fontPreset === preset.id
                return (
                  <button
                    key={preset.id}
                    type="button"
                    aria-pressed={active}
                    title={preset.description}
                    onClick={() => setFontPreset(preset.id)}
                    className={cn(
                      'flex w-full cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-left transition-colors',
                      active
                        ? 'bg-[var(--elevated)] text-[var(--foreground)]'
                        : 'text-[var(--foreground)] hover:bg-[var(--hover)]',
                    )}
                  >
                    <span className="min-w-0 flex-1">
                      <span
                        className="block truncate text-[13px] font-medium leading-snug"
                        style={{ fontFamily: preset.previewFont }}
                      >
                        {preset.label}
                      </span>
                      <span className="block truncate text-[11px] text-[var(--muted-foreground)]">
                        {preset.description}
                      </span>
                    </span>
                    {active && (
                      <Check
                        className="size-3.5 shrink-0 text-[var(--primary)]"
                        aria-hidden="true"
                      />
                    )}
                  </button>
                )
              })}
            </div>
          </div>

          <div className="border-t border-[var(--border)] pt-1">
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
          </div>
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
  headerRight,
  children,
}: Pick<
  ConsoleShellProps,
  'currentPath' | 'pageTitle' | 'headerRight' | 'children'
>) {
  const mobile = useIsMobileViewport()
  const fixedList =
    (currentPath === '/accounts' ||
      currentPath === '/keys' ||
      currentPath === '/logs' ||
      currentPath === '/logs/tasks') &&
    !mobile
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
      <div className="dk-page-header sticky top-0 z-20 flex min-h-[58px] shrink-0 flex-wrap items-center justify-between gap-x-4 gap-y-2 bg-[var(--canvas)] px-4 pt-[18px] pb-3 sm:px-6">
        <h1
          id="console-page-heading"
          tabIndex={-1}
          className="min-w-0 truncate text-[19px] leading-tight font-semibold tracking-[-0.02em] outline-none"
        >
          {pageTitle}
        </h1>
        {headerRight && (
          <div className="dk-seg-page shrink-0">{headerRight}</div>
        )}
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
  headerRight,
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
  const [commandOpen, setCommandOpen] = React.useState(false)
  const [helpOpen, setHelpOpen] = React.useState(false)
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

  // 全局快捷键：Ctrl/⌘ + K 切换命令面板（不与业务弹窗叠加）；非输入态且无浮层时 ? 打开快捷键帮助。
  React.useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.isComposing) return

      if (
        (event.metaKey || event.ctrlKey) &&
        !event.altKey &&
        !event.shiftKey &&
        event.key.toLowerCase() === 'k'
      ) {
        if (commandOpen) {
          event.preventDefault()
          setCommandOpen(false)
          return
        }
        // 若存在其他业务模态框/抽屉（除帮助弹窗与移动导航抽屉外），禁止叠加打开命令面板
        if (hasBlockingBusinessModal()) return
        // 在可编辑输入元素中按下 Ctrl+K（非 ⌘+K）时不抢占编辑器原生快捷键
        if (!event.metaKey && isEditableElement(event.target)) return
        event.preventDefault()
        setHelpOpen(false)
        if (drawerOpen) setDrawerOpen(false)
        setCommandOpen(true)
        return
      }

      if (
        event.key === '?' &&
        !event.ctrlKey &&
        !event.metaKey &&
        !event.altKey
      ) {
        if (isEditableElement(event.target)) return
        if (commandOpen || helpOpen || drawerOpen) return
        if (
          document.querySelector(
            '[role="dialog"], [role="alertdialog"], [role="listbox"], [role="menu"], [data-radix-popper-content-wrapper]',
          )
        ) {
          return
        }
        event.preventDefault()
        setHelpOpen(true)
      }
    }

    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [commandOpen, drawerOpen, helpOpen])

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
          <SidebarNav
            currentPath={currentPath}
            collapsed={collapsed}
            isDrawerViewport={false}
            resolveHref={resolveHref}
            onNavClick={handleNavClick}
          />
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
                <DialogContent
                  side="left"
                  data-shell-dialog="nav-drawer"
                  className="p-0"
                >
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
                  <SidebarNav
                    currentPath={currentPath}
                    collapsed={false}
                    isDrawerViewport
                    resolveHref={resolveHref}
                    onNavClick={handleNavClick}
                  />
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
            <button
              type="button"
              onClick={() => {
                setHelpOpen(false)
                setCommandOpen(true)
              }}
              title="打开命令面板 (Ctrl+K)"
              className="dk-cmd-trigger hidden h-[34px] w-[184px] shrink-0 cursor-pointer items-center justify-between gap-2 rounded-[9px] border border-[var(--border)] bg-[var(--card)] px-2.5 text-[13px] text-[var(--muted-foreground)] transition-[width,border-color,background-color] duration-[280ms] ease-[var(--dk-ease)] hover:w-[224px] hover:border-[var(--border-strong)] hover:text-[var(--foreground)] focus-visible:w-[224px] sm:inline-flex lg:w-[210px] lg:hover:w-[258px] lg:focus-visible:w-[258px]"
            >
              <span className="flex min-w-0 items-center gap-2">
                <Search className="size-3.5 shrink-0" aria-hidden="true" />
                <span className="truncate">搜索页面或命令…</span>
              </span>
              <kbd className="font-mono-tech shrink-0 rounded-[5px] border border-[var(--border)] bg-[var(--canvas)] px-1.5 py-0.5 text-[10.5px] leading-none font-medium text-[var(--subtle-foreground)]">
                Ctrl K
              </kbd>
            </button>
            <button
              type="button"
              aria-label="打开命令面板"
              title="打开命令面板 (Ctrl+K)"
              onClick={() => {
                setHelpOpen(false)
                setCommandOpen(true)
              }}
              className="inline-flex size-[34px] shrink-0 cursor-pointer items-center justify-center rounded-lg text-[var(--muted-foreground)] transition-colors hover:bg-[var(--hover)] hover:text-[var(--foreground)] pointer-coarse:size-10 sm:hidden"
            >
              <Search className="size-[17px]" aria-hidden="true" />
            </button>
            <button
              type="button"
              aria-label="快捷键与帮助"
              title="快捷键与帮助 (?)"
              onClick={() => {
                setCommandOpen(false)
                setHelpOpen(true)
              }}
              className="inline-flex size-[34px] shrink-0 cursor-pointer items-center justify-center rounded-lg text-[var(--muted-foreground)] transition-colors hover:bg-[var(--hover)] hover:text-[var(--foreground)] pointer-coarse:size-10"
            >
              <HelpCircle className="size-[17px]" aria-hidden="true" />
            </button>
            <ThemeControl />
            <AdminMenu
              versionLabel={versionLabel}
              onLogout={onLogout}
              onPasswordChanged={onPasswordChanged}
            />
          </div>
        </header>
        <PageCanvas
          currentPath={currentPath}
          pageTitle={pageTitle}
          headerRight={headerRight}
        >
          {children}
        </PageCanvas>
      </div>

      <CommandPaletteDialog
        open={commandOpen}
        onOpenChange={setCommandOpen}
        currentPath={currentPath}
        onNavigate={onNavigate}
        onOpenShortcutsHelp={() => setHelpOpen(true)}
      />
      <ShortcutsHelpDialog open={helpOpen} onOpenChange={setHelpOpen} />
    </div>
  )
}

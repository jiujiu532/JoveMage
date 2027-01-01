import * as React from 'react'
import {
  Activity,
  Check,
  ChevronRight,
  FileText,
  FlaskConical,
  HelpCircle,
  Images,
  KeyRound,
  LayoutDashboard,
  LogOut,
  Monitor,
  Moon,
  Network,
  PanelLeft,
  PanelLeftClose,
  PanelLeftOpen,
  Search,
  Sun,
  UserRound,
  Users,
} from 'lucide-react'
import { BrandMark } from '@/components/ui/brand-mark'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetTitle,
  SheetTrigger,
} from '@/components/ui/sheet'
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

type LucideIconComponent = React.ComponentType<{
  className?: string
  strokeWidth?: number
}>

interface SidebarNavItem {
  readonly to: SidebarNavPath
  readonly label: string
  readonly icon: LucideIconComponent
}

interface SidebarNavGroup {
  readonly id: string
  readonly label: string
  readonly items: readonly SidebarNavItem[]
}

interface BreadcrumbSegment {
  readonly label: string
  readonly to?: ConsoleNavPath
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
      { to: '/logs', label: '日志管理', icon: FileText },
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
  readonly icon: LucideIconComponent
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

function resolveBreadcrumbs(
  currentPath: ConsoleShellCurrentPath,
  pageTitle: string,
): readonly BreadcrumbSegment[] {
  if (currentPath === '/logs') {
    const trimmedTitle = pageTitle.trim()
    const leafLabel =
      !trimmedTitle || trimmedTitle === '日志管理' ? '系统日志' : trimmedTitle
    return [
      { label: '运维' },
      { label: '日志管理', to: '/logs' },
      { label: leafLabel },
    ]
  }
  if (currentPath === '/logs/tasks') {
    return [
      { label: '运维' },
      { label: '日志管理', to: '/logs' },
      { label: '图片任务' },
    ]
  }
  for (const group of NAV_GROUPS) {
    const matched = group.items.find((item) => item.to === currentPath)
    if (matched) {
      return [{ label: group.label }, { label: matched.label }]
    }
  }
  return [{ label: pageTitle }]
}

function isMacPlatform(): boolean {
  if (typeof navigator === 'undefined') return false
  const nav = navigator as Navigator & {
    userAgentData?: { platform?: string }
  }
  const platform =
    nav.userAgentData?.platform || navigator.platform || navigator.userAgent || ''
  return /mac|iphone|ipad|ipod/i.test(platform)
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

function hasAnyOpenOverlay(): boolean {
  return Boolean(
    document.querySelector(
      '[role="dialog"], [role="alertdialog"], [role="listbox"], [role="menu"], [data-slot="popover-content"][data-state="open"], [data-slot="select-content"][data-state="open"]',
    ),
  )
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
        className={cn(
          'group/navtrack relative flex flex-col',
          collapsed ? 'gap-0' : 'gap-[14px]',
        )}
      >
        <span
          ref={pillRef}
          aria-hidden="true"
          data-animate="false"
          className="dk-nav-pill"
          style={{ opacity: 0 }}
        />
        {NAV_GROUPS.map((group, groupIndex) => (
          <div
            key={group.id}
            role="group"
            aria-label={group.label}
            className="flex flex-col"
          >
            {collapsed ? (
              groupIndex > 0 ? (
                <div
                  aria-hidden="true"
                  data-slot="sidebar-group-divider"
                  className="flex h-5 w-9 shrink-0 items-center justify-center"
                >
                  <span className="h-px w-5 rounded-full bg-[var(--border)]" />
                </div>
              ) : null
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
                      strokeWidth={1.75}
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
            data-slot="topbar-user-trigger"
            aria-label="管理员菜单"
            title="管理员菜单"
            className="grid size-[34px] shrink-0 cursor-pointer place-items-center rounded-lg border border-transparent transition-colors hover:border-[var(--border)] hover:bg-[var(--hover)] data-[state=open]:border-[var(--border)] data-[state=open]:bg-[var(--hover)] pointer-coarse:size-10"
          >
            <span className="grid size-7 place-items-center rounded-[7px] border border-[var(--border-strong)] bg-[var(--solid-pill,var(--primary-solid))] text-[var(--solid-pill-foreground,var(--primary-solid-foreground))] shadow-[var(--shadow-sm)]">
              <UserRound
                className="size-4"
                strokeWidth={1.75}
                aria-hidden="true"
              />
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
            <span className="dk-ver-badge font-mono-tech rounded-md border border-[var(--border)] bg-[var(--elevated)] px-1.5 py-0.5 text-[11px] leading-none font-medium text-[var(--muted-foreground)] num-tabular">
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
                    <Icon
                      className="size-3.5 shrink-0"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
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
                        strokeWidth={1.75}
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
                <KeyRound
                  className="size-4"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                修改密码
              </button>
            )}
            <button
              type="button"
              disabled={loggingOut}
              className={cn(
                rowClass,
                'text-[var(--err-text,var(--status-abnormal))] hover:bg-[var(--err-soft,var(--status-abnormal-bg))]',
              )}
              onClick={() => void handleLogoutClick()}
            >
              <LogOut
                className="size-4"
                strokeWidth={1.75}
                aria-hidden="true"
              />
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
      currentPath === '/logs/tasks' ||
      currentPath === '/gallery') &&
    !mobile
  const canvasRef = React.useRef<HTMLElement>(null)
  const contentRef = React.useRef<HTMLDivElement>(null)
  const [longPage, setLongPage] = React.useState(false)
  const [scrolledState, setScrolledState] = React.useState<{
    path: ConsoleShellCurrentPath
    scrolled: boolean
  }>({ path: currentPath, scrolled: false })
  const scrolled =
    !fixedList &&
    scrolledState.path === currentPath &&
    scrolledState.scrolled

  // 路由切换在绘制前归零主画布滚动位，避免从已滚动页面切换时页头底线闪现。
  React.useLayoutEffect(() => {
    const canvas = canvasRef.current
    if (canvas) {
      canvas.scrollTop = 0
    }
  }, [currentPath])

  // 分别观察视口和自然高度正文，异步快照、折叠换行和窗口缩放都会改变 1.6 屏阈值状态。
  React.useLayoutEffect(() => {
    const canvas = canvasRef.current
    const content = contentRef.current
    if (
      fixedList ||
      !canvas ||
      !content ||
      typeof ResizeObserver === 'undefined'
    ) {
      return
    }
    const update = () => {
      const isLong =
        canvas.clientHeight > 0 &&
        canvas.scrollHeight > canvas.clientHeight * 1.6
      setLongPage((prev) => (prev === isLong ? prev : isLong))
    }
    const observer = new ResizeObserver(update)
    observer.observe(canvas)
    observer.observe(content)
    return () => observer.disconnect()
  }, [fixedList])

  const handleScroll = React.useCallback(() => {
    if (fixedList) return
    const canvas = canvasRef.current
    if (!canvas) return
    const next = canvas.scrollTop > 4
    setScrolledState((prev) =>
      prev.path === currentPath && prev.scrolled === next
        ? prev
        : { path: currentPath, scrolled: next },
    )
  }, [currentPath, fixedList])

  return (
    <main
      ref={canvasRef}
      data-slot="app-canvas"
      data-scroll-long={!fixedList && longPage ? 'true' : 'false'}
      data-canvas-scrolled={scrolled ? 'true' : undefined}
      onScroll={handleScroll}
      style={fixedList ? { overflow: 'hidden' } : undefined}
      className={cn(
        'dk-inset relative min-h-0 min-w-0 flex-1 border-t bg-[var(--canvas)] min-[961px]:rounded-tl-2xl min-[961px]:border-l',
        fixedList
          ? 'flex flex-col overflow-hidden'
          : 'scroll-pt-[58px] overflow-x-hidden overflow-y-scroll overscroll-contain',
      )}
    >
      <div
        data-slot="page-header"
        data-scrolled={scrolled ? 'true' : undefined}
        className="dk-page-header sticky top-0 z-[25] flex min-h-[58px] shrink-0 flex-wrap items-center justify-between gap-x-4 gap-y-2 border-b border-transparent bg-[var(--canvas)] px-4 pt-[18px] pb-3 transition-[border-color] duration-180 data-[scrolled=true]:border-[var(--border)] sm:px-6"
      >
        <h1
          id="console-page-heading"
          tabIndex={-1}
          className="min-w-0 truncate text-[19px] leading-tight font-semibold tracking-[-0.02em] outline-none"
        >
          {pageTitle}
        </h1>
        {headerRight && <div className="shrink-0">{headerRight}</div>}
      </div>
      <div
        ref={contentRef}
        className={cn(
          'min-w-0 px-4 sm:px-6',
          fixedList
            ? 'flex min-h-0 flex-1 flex-col overflow-hidden'
            : 'flex grow shrink-0 flex-col pt-2 pb-6',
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
  const sidebarInset = isDrawerViewport ? '0px' : collapsed ? '60px' : '228px'
  const breadcrumbs = resolveBreadcrumbs(currentPath, pageTitle)
  const shortcutHint = isMacPlatform() ? '⌘K' : 'Ctrl K'

  const toggleDesktopSidebar = React.useCallback(() => {
    setDesktopCollapsed((prev) => {
      const next = !prev
      writeSidebarCollapsedPreference(next)
      return next
    })
  }, [])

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

  // 全局快捷键：Ctrl/⌘ + K 切换命令面板；非输入态且无浮层时 `[` 折叠/展开桌面侧栏，`?` 打开快捷键帮助。
  React.useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.isComposing || event.keyCode === 229) {
        return
      }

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
        event.key === '[' &&
        !event.ctrlKey &&
        !event.metaKey &&
        !event.altKey &&
        !isDrawerViewport
      ) {
        if (isEditableElement(event.target)) return
        if (commandOpen || helpOpen || drawerOpen) return
        if (hasAnyOpenOverlay()) return
        event.preventDefault()
        toggleDesktopSidebar()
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
        if (hasAnyOpenOverlay()) return
        event.preventDefault()
        setHelpOpen(true)
      }
    }

    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [
    commandOpen,
    drawerOpen,
    helpOpen,
    isDrawerViewport,
    toggleDesktopSidebar,
  ])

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
    <div
      data-slot="app-frame"
      style={{ '--dk-sidebar-inset': sidebarInset } as React.CSSProperties}
      className={cn(
        'dk-app-frame flex h-dvh w-full overflow-hidden bg-[var(--shell)] text-[var(--foreground)]',
        collapsed && 'is-collapsed',
      )}
    >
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
                <span className="shrink-0 text-[15.5px] font-bold tracking-[-0.02em]">
                  JoveMage
                </span>
                <span className="dk-ver-inline font-mono-tech shrink-0 text-[10.5px] text-[var(--muted-foreground)]">
                  {versionLabel}
                </span>
              </a>
            )}
            <button
              type="button"
              aria-label={toggleLabel}
              title={toggleLabel}
              aria-expanded={!collapsed}
              onClick={toggleDesktopSidebar}
              className={cn(
                'group/toggle relative grid shrink-0 cursor-pointer place-items-center rounded-lg border border-transparent text-[var(--muted-foreground)] transition-[background-color,border-color,color] duration-150',
                collapsed
                  ? 'dk-collapsed-toggle size-9 hover:border-[var(--border)] hover:bg-[var(--card)] hover:text-[var(--foreground)] group-hover/sidebar:border-[var(--border)] group-hover/sidebar:bg-[var(--card)] focus-visible:border-[var(--border)] focus-visible:bg-[var(--card)]'
                  : 'size-7 hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
              )}
            >
              {collapsed ? (
                <>
                  <span
                    aria-hidden="true"
                    className="dk-collapsed-logo pointer-events-none absolute inset-0 grid place-items-center transition-[opacity,transform] duration-180 ease-[var(--dk-ease)] group-hover/sidebar:scale-[0.82] group-hover/sidebar:opacity-0 group-focus-visible/toggle:scale-[0.82] group-focus-visible/toggle:opacity-0"
                  >
                    <BrandMark size={28} />
                  </span>
                  <span
                    aria-hidden="true"
                    className="dk-collapsed-expand pointer-events-none absolute inset-0 grid scale-[0.82] place-items-center opacity-0 transition-[opacity,transform] duration-180 ease-[var(--dk-ease)] group-hover/sidebar:scale-100 group-hover/sidebar:opacity-100 group-focus-visible/toggle:scale-100 group-focus-visible/toggle:opacity-100"
                  >
                    <PanelLeftOpen
                      className="size-4"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  </span>
                </>
              ) : (
                <PanelLeftClose
                  className="size-4"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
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
              <Sheet open={drawerOpen} onOpenChange={setDrawerOpen}>
                <SheetTrigger asChild>
                  <button
                    type="button"
                    aria-label="打开导航菜单"
                    className="grid size-10 shrink-0 cursor-pointer place-items-center rounded-lg border border-transparent text-[var(--muted-foreground)] transition-colors hover:border-[var(--border)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
                  >
                    <PanelLeft
                      className="size-[18px]"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  </button>
                </SheetTrigger>
                <SheetContent
                  side="left"
                  data-shell-dialog="nav-drawer"
                  className="p-0"
                >
                  <div className="flex h-14 shrink-0 items-center gap-2 px-4 pr-12">
                    <BrandMark size={28} />
                    <SheetTitle className="shrink-0 text-[16px] font-bold tracking-[-0.02em]">
                      JoveMage
                    </SheetTitle>
                    <span className="dk-ver-inline font-mono-tech shrink-0 text-[11px] text-[var(--muted-foreground)]">
                      {versionLabel}
                    </span>
                  </div>
                  <SheetDescription className="sr-only">
                    选择要访问的控制台页面
                  </SheetDescription>
                  <SidebarNav
                    currentPath={currentPath}
                    collapsed={false}
                    isDrawerViewport
                    resolveHref={resolveHref}
                    onNavClick={handleNavClick}
                  />
                </SheetContent>
              </Sheet>
            )}
            <nav
              aria-label="面包屑"
              data-slot="breadcrumb"
              className="flex min-w-0 items-center gap-1.5 text-[13px]"
            >
              {breadcrumbs.map((segment, index) => {
                const isLast = index === breadcrumbs.length - 1
                return (
                  <React.Fragment key={`${segment.label}-${index}`}>
                    {index > 0 && (
                      <ChevronRight
                        strokeWidth={1.75}
                        aria-hidden="true"
                        className="hidden size-3.5 shrink-0 text-[var(--subtle-foreground)] sm:inline"
                      />
                    )}
                    {!isLast && segment.to ? (
                      <a
                        href={resolveHref(segment.to)}
                        onClick={(event) => handleNavClick(event, segment.to!)}
                        className="hidden shrink-0 truncate rounded px-1 py-0.5 text-[var(--muted-foreground)] transition-colors hover:bg-[var(--hover)] hover:text-[var(--foreground)] sm:inline"
                      >
                        {segment.label}
                      </a>
                    ) : isLast ? (
                      <span
                        aria-current="page"
                        className="truncate font-semibold text-[var(--foreground)]"
                      >
                        {segment.label}
                      </span>
                    ) : (
                      <span className="hidden shrink-0 truncate text-[var(--muted-foreground)] select-none sm:inline">
                        {segment.label}
                      </span>
                    )}
                  </React.Fragment>
                )
              })}
            </nav>
          </div>
          <div className="flex shrink-0 items-center gap-1">
            <button
              type="button"
              data-slot="command-trigger"
              data-open={commandOpen ? 'true' : undefined}
              onClick={() => {
                setHelpOpen(false)
                setCommandOpen(true)
              }}
              aria-label={`搜索页面或命令 (${shortcutHint})`}
              title={`搜索页面或命令 (${shortcutHint})`}
              className="dk-cmdk-trigger inline-flex h-[34px] min-w-[34px] shrink-0 cursor-pointer items-center justify-center gap-2 rounded-[9px] border bg-[var(--card)]/85 px-2 text-[12.5px] text-[var(--muted-foreground)] outline-none hover:bg-[var(--card)] hover:text-[var(--foreground)] focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] pointer-coarse:h-10 pointer-coarse:min-w-10 lg:justify-between lg:px-2.5"
            >
              <span className="inline-flex min-w-0 items-center gap-2">
                <Search
                  className="dk-cmdk-trigger-ico size-3.5 shrink-0"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span className="hidden truncate lg:inline">
                  搜索页面或命令…
                </span>
              </span>
              <kbd className="font-mono-tech hidden shrink-0 rounded-[5px] border border-[var(--border)] bg-[var(--canvas)] px-1.5 py-0.5 text-[10.5px] leading-none font-medium text-[var(--subtle-foreground)] lg:inline">
                {shortcutHint}
              </kbd>
            </button>
            <button
              type="button"
              aria-label="快捷键与帮助"
              title="快捷键与帮助 (?)"
              onClick={() => {
                setCommandOpen(false)
                setHelpOpen(true)
              }}
              className="inline-flex size-[34px] shrink-0 cursor-pointer items-center justify-center rounded-lg border border-transparent text-[var(--muted-foreground)] transition-colors hover:border-[var(--border)] hover:bg-[var(--hover)] hover:text-[var(--foreground)] pointer-coarse:size-10"
            >
              <HelpCircle
                className="size-[17px]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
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

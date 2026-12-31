import * as React from 'react'
import {
  Activity,
  Check,
  FileText,
  FlaskConical,
  HelpCircle,
  Images,
  KeyRound,
  LayoutDashboard,
  ListChecks,
  Monitor,
  Moon,
  Network,
  Search,
  Sun,
  Type,
  Users,
  X,
} from 'lucide-react'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { useTheme } from '@/hooks/useTheme'
import { FONT_PRESETS, setFontPreset, useFontPreset } from '@/lib/font'
import type { ThemeMode } from '@/lib/preferences'
import { cn } from '@/lib/utils'
import type { ConsoleNavPath, ConsoleShellCurrentPath } from './ConsoleShell'

export interface CommandPaletteDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  currentPath: ConsoleShellCurrentPath
  onNavigate: (to: ConsoleNavPath) => void
  onOpenShortcutsHelp: () => void
}

type CommandIcon = React.ComponentType<{
  className?: string
  strokeWidth?: number
}>

interface CommandItem {
  id: string
  group: 'navigation' | 'actions'
  label: string
  subtitle?: string
  pathHint?: string
  keywords: string
  icon: CommandIcon
  previewFont?: string
  active?: boolean
  onSelect: () => void
}

const ROUTE_COMMANDS: readonly {
  to: ConsoleNavPath
  label: string
  subtitle: string
  keywords: string
  icon: CommandIcon
}[] = [
  {
    to: '/',
    label: '概览',
    subtitle: '号池健康、调用趋势与渠道余额总览',
    keywords: 'overview home dashboard 首页 仪表盘 统计 概览 /',
    icon: LayoutDashboard,
  },
  {
    to: '/monitor',
    label: '实时监控',
    subtitle: '活跃请求、阶段耗时与慢调用观察',
    keywords: 'monitor realtime latency 实时 监控 延迟 阶段 /monitor',
    icon: Activity,
  },
  {
    to: '/accounts',
    label: '账号管理',
    subtitle: '账号池状态、分组、冷却与额度探测',
    keywords: 'accounts pool quota cooldown 账号 号池 分组 探活 /accounts',
    icon: Users,
  },
  {
    to: '/keys',
    label: 'API 密钥',
    subtitle: '独立应用密钥、渠道授权与访问策略',
    keywords: 'keys api token secret 密钥 令牌 鉴权 /keys',
    icon: KeyRound,
  },
  {
    to: '/proxy',
    label: '代理管理',
    subtitle: '代理配置、代理组与出口运行态',
    keywords: 'proxy group profile egress 代理 代理组 出口 /proxy',
    icon: Network,
  },
  {
    to: '/logs',
    label: '日志管理',
    subtitle: '系统调用日志与内存运行日志窗口',
    keywords: 'logs system runtime 日志 系统日志 运行日志 /logs',
    icon: FileText,
  },
  {
    to: '/logs/tasks',
    label: '图片任务',
    subtitle: '生图任务追踪、计量结算与恢复状态',
    keywords: 'tasks image-tasks logs 图片任务 任务 追踪 恢复 /logs/tasks',
    icon: ListChecks,
  },
  {
    to: '/gallery',
    label: '图片管理',
    subtitle: '私图图库、标签维护与多副本存储运维',
    keywords: 'gallery images storage webdav 图库 图片 副本 存储 /gallery',
    icon: Images,
  },
  {
    to: '/debug',
    label: '单图检测',
    subtitle: '管理员单图诊断与待核验记录裁决',
    keywords: 'debug diagnostics pending verify 单图 检测 诊断 核验 /debug',
    icon: FlaskConical,
  },
] as const

const THEME_COMMANDS: readonly {
  mode: ThemeMode
  label: string
  subtitle: string
  keywords: string
  icon: CommandIcon
}[] = [
  {
    mode: 'light',
    label: '外观主题 · 浅色',
    subtitle: '切换至暖棉纸浅色外观',
    keywords: 'theme light appearance 主题 外观 明暗 浅色 暖棉纸 切换',
    icon: Sun,
  },
  {
    mode: 'dark',
    label: '外观主题 · 暗色',
    subtitle: '切换至黑曜石石墨暗色外观',
    keywords: 'theme dark appearance 主题 外观 明暗 暗色 黑曜石 切换',
    icon: Moon,
  },
  {
    mode: 'system',
    label: '外观主题 · 跟随系统',
    subtitle: '自动跟随操作系统浅色或暗色外观',
    keywords: 'theme system auto appearance 主题 外观 跟随系统 自动 切换',
    icon: Monitor,
  },
] as const

function matchesQuery(item: CommandItem, tokens: readonly string[]): boolean {
  if (tokens.length === 0) return true
  const haystack =
    `${item.label} ${item.subtitle ?? ''} ${item.pathHint ?? ''} ${item.keywords}`.toLowerCase()
  return tokens.every((token) => haystack.includes(token))
}

function CommandPaletteContent({
  currentPath,
  onOpenChange,
  onNavigate,
  onOpenShortcutsHelp,
}: Omit<CommandPaletteDialogProps, 'open'>) {
  const { mode, setMode } = useTheme()
  const fontPreset = useFontPreset()
  const [query, setQuery] = React.useState('')
  const [activeIndex, setActiveIndex] = React.useState(0)
  const inputRef = React.useRef<HTMLInputElement>(null)
  const optionRefs = React.useRef<Map<string, HTMLButtonElement>>(new Map())
  const listboxId = React.useId()

  const allItems = React.useMemo<CommandItem[]>(() => {
    const closeAnd = (fn: () => void) => () => {
      onOpenChange(false)
      fn()
    }

    const navItems: CommandItem[] = ROUTE_COMMANDS.map((route) => ({
      id: `nav:${route.to}`,
      group: 'navigation',
      label: route.label,
      subtitle: route.subtitle,
      pathHint: route.to,
      keywords: route.keywords,
      icon: route.icon,
      active: currentPath === route.to,
      onSelect: closeAnd(() => onNavigate(route.to)),
    }))

    const actionItems: CommandItem[] = [
      ...THEME_COMMANDS.map<CommandItem>((opt) => ({
        id: `action:theme:${opt.mode}`,
        group: 'actions',
        label: opt.label,
        subtitle: opt.subtitle,
        keywords: opt.keywords,
        icon: opt.icon,
        active: mode === opt.mode,
        onSelect: closeAnd(() => setMode(opt.mode)),
      })),
      ...FONT_PRESETS.map<CommandItem>((preset) => ({
        id: `action:font:${preset.id}`,
        group: 'actions',
        label: `排印字体 · ${preset.label}`,
        subtitle: preset.description,
        keywords: `font typography 字体 排印 ${preset.id} ${preset.label} ${preset.description}`,
        icon: Type,
        previewFont: preset.previewFont,
        active: fontPreset === preset.id,
        onSelect: closeAnd(() => setFontPreset(preset.id)),
      })),
      {
        id: 'action:shortcuts-help',
        group: 'actions',
        label: '打开快捷键与帮助',
        subtitle: '查看控制台全部可用键盘快捷键说明',
        keywords: 'shortcuts help keyboard ? 快捷键 帮助 键盘',
        icon: HelpCircle,
        onSelect: closeAnd(onOpenShortcutsHelp),
      },
    ]

    return [...navItems, ...actionItems]
  }, [
    currentPath,
    fontPreset,
    mode,
    onNavigate,
    onOpenChange,
    onOpenShortcutsHelp,
    setMode,
  ])

  const filteredItems = React.useMemo(() => {
    const tokens = query
      .trim()
      .toLowerCase()
      .split(/\s+/)
      .filter(Boolean)
    return allItems.filter((item) => matchesQuery(item, tokens))
  }, [allItems, query])

  const safeActiveIndex =
    filteredItems.length === 0
      ? -1
      : Math.min(Math.max(0, activeIndex), filteredItems.length - 1)
  const activeItem =
    safeActiveIndex >= 0 ? filteredItems[safeActiveIndex] : undefined

  React.useEffect(() => {
    if (!activeItem) return
    const node = optionRefs.current.get(activeItem.id)
    if (node && typeof node.scrollIntoView === 'function') {
      node.scrollIntoView({ block: 'nearest' })
    }
  }, [activeItem])

  const navMatches = filteredItems.filter((item) => item.group === 'navigation')
  const actionMatches = filteredItems.filter((item) => item.group === 'actions')

  const handleKeyDown = (event: React.KeyboardEvent<HTMLInputElement>) => {
    if (event.nativeEvent.isComposing) return
    if (filteredItems.length === 0) return

    if (event.key === 'ArrowDown') {
      event.preventDefault()
      setActiveIndex((prev) => (prev + 1) % filteredItems.length)
      return
    }
    if (event.key === 'ArrowUp') {
      event.preventDefault()
      setActiveIndex(
        (prev) => (prev - 1 + filteredItems.length) % filteredItems.length,
      )
      return
    }
    if (event.key === 'Home') {
      event.preventDefault()
      setActiveIndex(0)
      return
    }
    if (event.key === 'End') {
      event.preventDefault()
      setActiveIndex(filteredItems.length - 1)
      return
    }
    if (event.key === 'Enter' && activeItem) {
      event.preventDefault()
      activeItem.onSelect()
    }
  }

  const renderSection = (sectionTitle: string, items: readonly CommandItem[]) => {
    if (items.length === 0) return null
    return (
      <div className="py-1.5">
        <div
          role="presentation"
          className="px-3 pb-1 text-[11px] font-semibold tracking-[0.02em] text-[var(--subtle-foreground)]"
        >
          {sectionTitle}
        </div>
        <div className="space-y-0.5 px-1.5">
          {items.map((item) => {
            const index = filteredItems.indexOf(item)
            const highlighted = index === safeActiveIndex
            const Icon = item.icon
            const optionId = `${listboxId}-${item.id}`
            return (
              <button
                key={item.id}
                id={optionId}
                ref={(node) => {
                  if (node) {
                    optionRefs.current.set(item.id, node)
                  } else {
                    optionRefs.current.delete(item.id)
                  }
                }}
                type="button"
                role="option"
                tabIndex={-1}
                aria-selected={highlighted}
                aria-current={item.active ? 'true' : undefined}
                onMouseDown={(event) => event.preventDefault()}
                onMouseEnter={() => setActiveIndex(index)}
                onClick={item.onSelect}
                className={cn(
                  'flex w-full cursor-pointer items-center gap-2.5 rounded-[9px] px-2.5 py-2 text-left transition-colors',
                  highlighted
                    ? 'bg-[var(--elevated)] text-[var(--foreground)]'
                    : 'text-[var(--foreground)] hover:bg-[var(--hover)]',
                )}
              >
                <Icon
                  strokeWidth={1.75}
                  className={cn(
                    'size-4 shrink-0',
                    highlighted || item.active
                      ? 'text-[var(--primary-text)]'
                      : 'text-[var(--muted-foreground)]',
                  )}
                  aria-hidden="true"
                />
                <span className="min-w-0 flex-1">
                  <span
                    className="block truncate text-[13px] font-medium"
                    style={
                      item.previewFont
                        ? { fontFamily: item.previewFont }
                        : undefined
                    }
                  >
                    {item.label}
                  </span>
                  {item.subtitle && (
                    <span className="block truncate text-[11.5px] text-[var(--muted-foreground)]">
                      {item.subtitle}
                    </span>
                  )}
                </span>
                {item.pathHint && (
                  <span className="font-mono-tech shrink-0 text-[11px] text-[var(--subtle-foreground)]">
                    {item.pathHint}
                  </span>
                )}
                {item.active && (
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
    )
  }

  return (
    <>
      <DialogTitle className="sr-only">命令面板</DialogTitle>
      <DialogDescription className="sr-only">
        快速搜索控制台页面或切换主题、排印字体与快捷键帮助
      </DialogDescription>

      <div className="flex items-center gap-2 border-b border-[var(--border)] px-3.5 py-2.5">
        <Search
          strokeWidth={1.75}
          className="size-4 shrink-0 text-[var(--muted-foreground)]"
          aria-hidden="true"
        />
        <input
          ref={inputRef}
          type="text"
          role="combobox"
          aria-expanded="true"
          aria-autocomplete="list"
          aria-controls={listboxId}
          aria-activedescendant={
            activeItem ? `${listboxId}-${activeItem.id}` : undefined
          }
          aria-label="搜索页面或命令"
          placeholder="搜索页面、路径或快捷命令…"
          value={query}
          onChange={(event) => {
            setQuery(event.target.value)
            setActiveIndex(0)
          }}
          onKeyDown={handleKeyDown}
          className="h-7 min-w-0 flex-1 bg-transparent text-[14px] text-[var(--foreground)] placeholder:text-[var(--subtle-foreground)] outline-none"
        />
        {query.length > 0 && (
          <button
            type="button"
            aria-label="清空搜索"
            onClick={() => {
              setQuery('')
              setActiveIndex(0)
              inputRef.current?.focus()
            }}
            className="grid size-6 shrink-0 cursor-pointer place-items-center rounded-md text-[var(--muted-foreground)] transition-colors hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
          >
            <X className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
          </button>
        )}
        <kbd className="font-mono-tech shrink-0 rounded-[5px] border border-[var(--border)] bg-[var(--canvas)] px-1.5 py-0.5 text-[10.5px] leading-none font-medium text-[var(--subtle-foreground)]">
          Esc
        </kbd>
      </div>

      <div
        id={listboxId}
        role="listbox"
        aria-label="命令列表"
        className="console-scroll max-h-[min(60dvh,380px)] divide-y divide-[var(--border)]/70 overflow-y-auto"
      >
        {filteredItems.length === 0 ? (
          <div className="flex flex-col items-center justify-center px-6 py-10 text-center">
            <Search
              strokeWidth={1.75}
              className="mb-2 size-5 text-[var(--subtle-foreground)]"
              aria-hidden="true"
            />
            <p className="text-[13px] font-medium text-[var(--foreground)]">
              未找到匹配的页面或命令
            </p>
            <p className="mt-1 text-[12px] text-[var(--muted-foreground)]">
              可尝试输入页面名称、路径（如 /keys）或“主题”“字体”
            </p>
          </div>
        ) : (
          <>
            {renderSection('页面导航', navMatches)}
            {renderSection('快捷操作', actionMatches)}
          </>
        )}
      </div>

      <div className="flex items-center justify-between border-t border-[var(--border)] bg-[var(--canvas)]/60 px-3.5 py-2 text-[11.5px] text-[var(--subtle-foreground)]">
        <span>↑↓ 选择 · Enter 执行 · Esc 关闭</span>
        <span className="num-tabular">{filteredItems.length} 项可用</span>
      </div>
    </>
  )
}

export function CommandPaletteDialog({
  open,
  onOpenChange,
  currentPath,
  onNavigate,
  onOpenShortcutsHelp,
}: CommandPaletteDialogProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        hideCloseButton
        className="w-[min(520px,calc(100vw-24px))] overflow-hidden p-0"
      >
        {open && (
          <CommandPaletteContent
            currentPath={currentPath}
            onOpenChange={onOpenChange}
            onNavigate={onNavigate}
            onOpenShortcutsHelp={onOpenShortcutsHelp}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

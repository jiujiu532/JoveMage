/**
 * 管理控制台统一页面注册表（单一事实源）。
 *
 * 约束（design.md §1）：
 * - 仅声明静态元数据与组件动态 import，禁止读取 Pinia store 或发起网络请求。
 * - 路由注册、侧栏导航、激活高亮、页面标题、按需预加载与安全回跳全部消费本文件。
 */

export type PageLayout = 'standalone' | 'console'
export type NavGroup = 'primary' | 'utility'
export type ListQueryPolicyName = 'accounts' | 'keys' | 'logs' | 'imageTasks' | 'gallery'

export type SettingsTabId =
  | 'basic'
  | 'channel:chatgpt'
  | 'channel:vivify'
  | 'channel:igly'
  | 'api-docs'
  | 'image-errors'
  | 'storage'
  | 'backup'
  | 'security'

export type ConsolePageName =
  | 'dashboard'
  | 'monitor'
  | 'accounts'
  | 'keys'
  | 'logs'
  | 'gallery'
  | 'proxy'
  | 'settings'
  | 'debug'
  | 'docs'

export type LogsSubRouteName = 'logs-tasks'

export type SettingsRouteName =
  | 'settings-basic'
  | 'settings-channel-chatgpt'
  | 'settings-channel-vivify'
  | 'settings-channel-igly'
  | 'settings-api-docs'
  | 'settings-image-errors'
  | 'settings-storage'
  | 'settings-backup'
  | 'settings-security'

export type AppRouteName = 'setup' | 'login' | ConsolePageName | LogsSubRouteName | SettingsRouteName

export interface PageDefinition {
  readonly name: AppRouteName
  /** 规范应用相对路径（不含部署挂载前缀） */
  readonly canonicalPath: string
  /** 在 Vue Router 嵌套路由中的相对子路径（用于子记录声明） */
  readonly routePath: string
  readonly requiresAuth: boolean
  readonly layout: PageLayout
  /** 允许作为登录回跳目标（setup/login 为 false） */
  readonly allowAsRedirect: boolean
  /** 顶层 AppShell RouterView 稳定 key，避免子路由或查询变更重建容器 */
  readonly shellKey: string
  /** 父级导航标识，用于侧栏高亮（如所有 settings-* 均归属 'settings'） */
  readonly parentNav?: ConsolePageName
  readonly navGroup?: NavGroup
  readonly navOrder?: number
  /** 侧栏或页面主标题 */
  readonly title: string
  /** 顶部栏展示标题（含子栏目名称） */
  readonly pageTitle: string
  /** 设置子栏目 ID 与标签名 */
  readonly settingsTab?: SettingsTabId
  readonly tabLabel?: string
  readonly channelId?: 'chatgpt' | 'vivify' | 'igly'
  /** SVG 24x24 图标路径 */
  readonly icon?: string
  /** KeepAlive 缓存组件名（仅 Dashboard） */
  readonly keepAliveName?: string
  readonly queryPolicy?: ListQueryPolicyName
  readonly isSetup?: boolean
  readonly isLogin?: boolean
  readonly loader?: () => Promise<unknown>
}

export const SETTINGS_TAB_PAGES: readonly PageDefinition[] = [
  {
    name: 'settings-basic',
    canonicalPath: '/settings/basic',
    routePath: 'basic',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'settings',
    parentNav: 'settings',
    title: '系统设置',
    pageTitle: '系统设置 · 基础配置',
    settingsTab: 'basic',
    tabLabel: '基础配置',
  },
  {
    name: 'settings-channel-chatgpt',
    canonicalPath: '/settings/channels/chatgpt',
    routePath: 'channels/chatgpt',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'settings',
    parentNav: 'settings',
    title: '系统设置',
    pageTitle: '系统设置 · ChatGPT',
    settingsTab: 'channel:chatgpt',
    tabLabel: 'ChatGPT',
    channelId: 'chatgpt',
  },
  {
    name: 'settings-channel-vivify',
    canonicalPath: '/settings/channels/vivify',
    routePath: 'channels/vivify',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'settings',
    parentNav: 'settings',
    title: '系统设置',
    pageTitle: '系统设置 · Vivify',
    settingsTab: 'channel:vivify',
    tabLabel: 'Vivify',
    channelId: 'vivify',
  },
  {
    name: 'settings-channel-igly',
    canonicalPath: '/settings/channels/igly',
    routePath: 'channels/igly',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'settings',
    parentNav: 'settings',
    title: '系统设置',
    pageTitle: '系统设置 · igly',
    settingsTab: 'channel:igly',
    tabLabel: 'igly',
    channelId: 'igly',
  },
  {
    name: 'settings-api-docs',
    canonicalPath: '/settings/api-docs',
    routePath: 'api-docs',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'settings',
    parentNav: 'settings',
    title: '系统设置',
    pageTitle: '系统设置 · 接口接入',
    settingsTab: 'api-docs',
    tabLabel: '接口接入',
  },
  {
    name: 'settings-image-errors',
    canonicalPath: '/settings/image-errors',
    routePath: 'image-errors',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'settings',
    parentNav: 'settings',
    title: '系统设置',
    pageTitle: '系统设置 · 图片错误',
    settingsTab: 'image-errors',
    tabLabel: '图片错误',
  },
  {
    name: 'settings-storage',
    canonicalPath: '/settings/storage',
    routePath: 'storage',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'settings',
    parentNav: 'settings',
    title: '系统设置',
    pageTitle: '系统设置 · 图片存储',
    settingsTab: 'storage',
    tabLabel: '图片存储',
  },
  {
    name: 'settings-backup',
    canonicalPath: '/settings/backup',
    routePath: 'backup',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'settings',
    parentNav: 'settings',
    title: '系统设置',
    pageTitle: '系统设置 · 数据备份',
    settingsTab: 'backup',
    tabLabel: '数据备份',
  },
  {
    name: 'settings-security',
    canonicalPath: '/settings/security',
    routePath: 'security',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'settings',
    parentNav: 'settings',
    title: '系统设置',
    pageTitle: '系统设置 · 访问控制',
    settingsTab: 'security',
    tabLabel: '访问控制',
  },
] as const

export const STANDALONE_PAGES: readonly PageDefinition[] = [
  {
    name: 'setup',
    canonicalPath: '/setup',
    routePath: '/setup',
    requiresAuth: false,
    layout: 'standalone',
    allowAsRedirect: false,
    shellKey: 'setup',
    title: '首次安装',
    pageTitle: '首次安装',
    isSetup: true,
    loader: () => import('../views/Setup.vue'),
  },
  {
    name: 'login',
    canonicalPath: '/login',
    routePath: '/login',
    requiresAuth: false,
    layout: 'standalone',
    allowAsRedirect: false,
    shellKey: 'login',
    title: '管理员登录',
    pageTitle: '管理员登录',
    isLogin: true,
    loader: () => import('../views/Login.vue'),
  },
] as const

export const CONSOLE_TOP_PAGES: readonly PageDefinition[] = [
  {
    name: 'dashboard',
    canonicalPath: '/',
    routePath: '',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'dashboard',
    parentNav: 'dashboard',
    navGroup: 'primary',
    navOrder: 10,
    title: '概览中心',
    pageTitle: '概览中心',
    icon: 'M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h6v6h-6z',
    keepAliveName: 'Dashboard',
    loader: () => import('../views/Dashboard.vue'),
  },
  {
    name: 'monitor',
    canonicalPath: '/monitor',
    routePath: 'monitor',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'monitor',
    parentNav: 'monitor',
    navGroup: 'primary',
    navOrder: 20,
    title: '实时监控',
    pageTitle: '实时监控',
    icon: 'M3 12h4l2.5-6 4 12 2.5-6h5',
    loader: () => import('../views/Monitor.vue'),
  },
  {
    name: 'accounts',
    canonicalPath: '/accounts',
    routePath: 'accounts',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'accounts',
    parentNav: 'accounts',
    navGroup: 'primary',
    navOrder: 30,
    title: '账号管理',
    pageTitle: '账号管理',
    icon: 'M12 11a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7zM5 20c0-3.3 3.1-5.5 7-5.5s7 2.2 7 5.5',
    queryPolicy: 'accounts',
    loader: () => import('../views/Accounts.vue'),
  },
  {
    name: 'keys',
    canonicalPath: '/keys',
    routePath: 'keys',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'keys',
    parentNav: 'keys',
    navGroup: 'primary',
    navOrder: 40,
    title: 'API 密钥',
    pageTitle: 'API 密钥',
    icon: 'M15 7a4 4 0 1 1-3.46 6H9v2H7v2H4v-3l5.54-5.54A4 4 0 0 1 15 7zm1 2a1 1 0 1 0 0 2 1 1 0 0 0 0-2z',
    queryPolicy: 'keys',
    loader: () => import('../views/Keys.vue'),
  },
  {
    name: 'logs',
    canonicalPath: '/logs',
    routePath: 'logs',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'logs',
    parentNav: 'logs',
    navGroup: 'primary',
    navOrder: 50,
    title: '日志管理',
    pageTitle: '日志管理',
    icon: 'M8 6h13M8 12h13M8 18h13M3.5 6h.5M3.5 12h.5M3.5 18h.5',
    queryPolicy: 'logs',
    loader: () => import('../views/Logs.vue'),
  },
  {
    name: 'gallery',
    canonicalPath: '/gallery',
    routePath: 'gallery',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'gallery',
    parentNav: 'gallery',
    navGroup: 'primary',
    navOrder: 60,
    title: '图片管理',
    pageTitle: '图片管理',
    icon: 'M4 5h16a1 1 0 0 1 1 1v12a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1zm4 4.5A1.5 1.5 0 1 0 8 6.5a1.5 1.5 0 0 0 0 3zM3 17l5-4 4 3 4-4 5 4',
    queryPolicy: 'gallery',
    loader: () => import('../views/Gallery.vue'),
  },
  {
    name: 'proxy',
    canonicalPath: '/proxy',
    routePath: 'proxy',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'proxy',
    parentNav: 'proxy',
    navGroup: 'primary',
    navOrder: 70,
    title: '代理管理',
    pageTitle: '代理管理',
    icon: 'M12 3l7 3v5c0 4.5-3 8-7 9.5C8 19 5 15.5 5 11V6zm0 6.5a1.5 1.5 0 0 1 1 2.8V15h-2v-2.7a1.5 1.5 0 0 1 1-2.8z',
    loader: () => import('../views/Proxy.vue'),
  },
  {
    name: 'settings',
    canonicalPath: '/settings',
    routePath: 'settings',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'settings',
    parentNav: 'settings',
    navGroup: 'primary',
    navOrder: 80,
    title: '系统设置',
    pageTitle: '系统设置',
    icon: 'M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6zm7.5-3a7.6 7.6 0 0 0-.1-1.2l2-1.5-2-3.4-2.3 1a7.7 7.7 0 0 0-2-1.2L14.5 3h-5l-.6 2.7a7.7 7.7 0 0 0-2 1.2l-2.3-1-2 3.4 2 1.5a7.6 7.6 0 0 0 0 2.4l-2 1.5 2 3.4 2.3-1a7.7 7.7 0 0 0 2 1.2l.6 2.7h5l.6-2.7a7.7 7.7 0 0 0 2-1.2l2.3 1 2-3.4-2-1.5c.06-.4.1-.8.1-1.2z',
    loader: () => import('../views/Settings.vue'),
  },
  {
    name: 'debug',
    canonicalPath: '/debug',
    routePath: 'debug',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'debug',
    parentNav: 'debug',
    navGroup: 'utility',
    navOrder: 90,
    title: '单图检测',
    pageTitle: '单图检测',
    icon: 'M14.5 6.5a4 4 0 0 0-5.6 5L4 16.4V20h3.6l4.9-4.9a4 4 0 0 0 5-5.6l-2.8 2.8-2.1-2.1zM17 3l4 4-1.5 1.5-4-4z',
    loader: () => import('../views/DebugCenter.vue'),
  },
  {
    name: 'docs',
    canonicalPath: '/docs',
    routePath: 'docs',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'docs',
    parentNav: 'docs',
    navGroup: 'utility',
    navOrder: 100,
    title: '接口文档',
    pageTitle: '接口文档',
    icon: 'M4 5.5A2.5 2.5 0 0 1 6.5 3H20v18H6.5A2.5 2.5 0 0 1 4 18.5v-13zM4 18.5A2.5 2.5 0 0 1 6.5 16H20',
    loader: () => import('../views/Docs.vue'),
  },
] as const

export const LOGS_SUB_PAGES: readonly PageDefinition[] = [
  {
    name: 'logs-tasks',
    canonicalPath: '/logs/tasks',
    routePath: 'logs/tasks',
    requiresAuth: true,
    layout: 'console',
    allowAsRedirect: true,
    shellKey: 'logs',
    parentNav: 'logs',
    title: '日志管理',
    pageTitle: '日志管理 · 图片任务',
    queryPolicy: 'imageTasks',
    loader: () => import('../views/Logs.vue'),
  },
] as const

export const ALL_PAGE_DEFINITIONS: readonly PageDefinition[] = [
  ...STANDALONE_PAGES,
  ...CONSOLE_TOP_PAGES,
  ...LOGS_SUB_PAGES,
  ...SETTINGS_TAB_PAGES,
]

export const PAGE_BY_NAME: ReadonlyMap<string, PageDefinition> = new Map(
  ALL_PAGE_DEFINITIONS.map((page) => [page.name, page]),
)

export const PAGE_BY_PATH: ReadonlyMap<string, PageDefinition> = new Map(
  ALL_PAGE_DEFINITIONS.map((page) => [page.canonicalPath, page]),
)

export const SETTINGS_PAGE_BY_TAB: ReadonlyMap<SettingsTabId, PageDefinition> = new Map(
  SETTINGS_TAB_PAGES.map((page) => [page.settingsTab!, page]),
)

/** 明确的路径别名（如 `/settings` 规范化至 `settings-basic`） */
export const PATH_ALIASES: ReadonlyMap<string, AppRouteName> = new Map([
  ['/settings', 'settings-basic'],
])

export const PRIMARY_NAV_PAGES: readonly PageDefinition[] = CONSOLE_TOP_PAGES
  .filter((page) => page.navGroup === 'primary')
  .slice()
  .sort((a, b) => (a.navOrder ?? 0) - (b.navOrder ?? 0))

export const UTILITY_NAV_PAGES: readonly PageDefinition[] = CONSOLE_TOP_PAGES
  .filter((page) => page.navGroup === 'utility')
  .slice()
  .sort((a, b) => (a.navOrder ?? 0) - (b.navOrder ?? 0))

export const CACHED_CONSOLE_VIEW_NAMES: readonly string[] = CONSOLE_TOP_PAGES
  .map((page) => page.keepAliveName)
  .filter((name): name is string => Boolean(name))

export function getPageByName(name: unknown): PageDefinition | undefined {
  const key = String(name ?? '').trim()
  return key ? PAGE_BY_NAME.get(key) : undefined
}

export function getPageBySettingsTab(tab: string | null | undefined): PageDefinition | undefined {
  const key = String(tab ?? '').trim() as SettingsTabId
  return SETTINGS_PAGE_BY_TAB.get(key)
}

export function getConsoleLoaderByNav(navName: ConsolePageName): (() => Promise<unknown>) | undefined {
  return PAGE_BY_NAME.get(navName)?.loader
}

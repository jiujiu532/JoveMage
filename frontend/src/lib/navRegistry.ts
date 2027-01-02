import type { LucideIcon } from 'lucide-react'
import {
  Activity,
  ArchiveRestore,
  BookOpen,
  ClipboardList,
  FileText,
  FlaskConical,
  HardDrive,
  Images,
  KeyRound,
  LayoutDashboard,
  ListChecks,
  Network,
  Settings,
  Users,
} from 'lucide-react'

/**
 * JoveMage 控制台统一导航与页面注册表（单一事实源 · C01 / D1）。
 *
 * 架构不变量：
 * 1. 仅声明静态元数据与纯函数解析器，严禁访问 store、读取浏览器存储、发起网络请求或导入业务页面组件；
 * 2. 固定 5 个视觉分组（监控 / 资源 / 图片 / 运维 / 系统）与 13 个同级一级页面，顺序由 `order` 冻结；
 * 3. `availability` 严格区分「是否已交付开放」与「运行期请求加载失败」：未交付项不渲染死入口、不开放空壳路由；
 * 4. 完整登记旧版 22 条路径（2 壳外 + 10 顶级 + 1 `/logs/tasks` + 9 `/settings/*`）与新增子路由归属及别名解析，
 *    迁移期按业务域就绪状态统一切换，避免别名死循环或指向未交付页面。
 */

export type ConsoleNavGroupId =
  | 'monitoring'
  | 'resources'
  | 'media'
  | 'operations'
  | 'system'

export type ConsolePageId =
  | 'overview'
  | 'monitor'
  | 'accounts'
  | 'keys'
  | 'proxy'
  | 'gallery'
  | 'storage'
  | 'calls'
  | 'operations'
  | 'diagnostics'
  | 'settings'
  | 'backups'
  | 'docs'

export type StandaloneRouteId = 'setup' | 'login'
export type ConsoleRouteId =
  | StandaloneRouteId
  | ConsolePageId
  | 'image-tasks'

export type ConsolePageAvailability = 'available' | 'pending'

export type ConsoleSearchPolicy =
  | 'none'
  | 'login-redirect'
  | 'accounts'
  | 'keys'
  | 'logs'
  | 'image-tasks'
  | 'gallery'
  | 'storage-sync'
  | 'task-logs'

export type ConsoleLayoutMode = 'scroll' | 'fixed-list'

export type ConsolePrimaryPath =
  | '/'
  | '/monitor'
  | '/accounts'
  | '/keys'
  | '/proxy'
  | '/gallery'
  | '/storage'
  | '/logs'
  | '/task-logs'
  | '/debug'
  | '/settings'
  | '/backups'
  | '/docs'

export type ConsoleSubRoutePath =
  | '/logs/tasks'
  | '/storage/sync'
  | '/storage/maintenance'
  | '/settings/basic'
  | '/settings/channels/chatgpt'
  | '/settings/channels/vivify'
  | '/settings/channels/igly'
  | '/settings/api-docs'
  | '/settings/image-errors'
  | '/settings/security'

export type ConsoleLegacyAliasPath =
  | '/settings/storage'
  | '/settings/backup'

export type ConsoleKnownNavPath =
  | ConsolePrimaryPath
  | ConsoleSubRoutePath

export type ConsoleAllKnownPath =
  | '/setup'
  | '/login'
  | ConsoleKnownNavPath
  | ConsoleLegacyAliasPath

export type ConsoleIconKey =
  | 'layout-dashboard'
  | 'activity'
  | 'users'
  | 'key-round'
  | 'network'
  | 'images'
  | 'hard-drive'
  | 'file-text'
  | 'clipboard-list'
  | 'flask-conical'
  | 'settings'
  | 'archive-restore'
  | 'book-open'
  | 'list-checks'

export const CONSOLE_ICON_MAP: Readonly<Record<ConsoleIconKey, LucideIcon>> = {
  'layout-dashboard': LayoutDashboard,
  activity: Activity,
  users: Users,
  'key-round': KeyRound,
  network: Network,
  images: Images,
  'hard-drive': HardDrive,
  'file-text': FileText,
  'clipboard-list': ClipboardList,
  'flask-conical': FlaskConical,
  settings: Settings,
  'archive-restore': ArchiveRestore,
  'book-open': BookOpen,
  'list-checks': ListChecks,
}

export interface ConsoleNavGroupDef {
  readonly id: ConsoleNavGroupId
  readonly order: number
  readonly label: string
}

export interface ConsoleSubRouteDef {
  readonly path: ConsoleSubRoutePath
  readonly title: string
  readonly searchPolicy: ConsoleSearchPolicy
  readonly layoutMode?: ConsoleLayoutMode
}

export interface ConsolePageDef {
  readonly pageId: ConsolePageId
  readonly group: ConsoleNavGroupId
  readonly order: number
  /** 最终 V1 正式一级标题 */
  readonly title: string
  /** 过渡期（如 C04 完成前 `/logs` 仍承载日志管理与 `/logs/tasks`）使用的展示标题 */
  readonly transitionalTitle?: string
  readonly subtitle: string
  readonly transitionalSubtitle?: string
  readonly keywords: string
  readonly transitionalKeywords?: string
  readonly icon: ConsoleIconKey
  /** 侧栏与主入口规范路径 */
  readonly path: ConsolePrimaryPath
  /** 访问主入口时规范化重定向到的默认子路径（如 `/settings` -> `/settings/basic`） */
  readonly defaultCanonicalPath?: ConsoleSubRoutePath
  /** 归属该一级页面高亮的内部子路由 */
  readonly subRoutes: readonly ConsoleSubRouteDef[]
  /** 旧书签别名（仅在目标页已交付时映射，未交付前绝不落入空壳） */
  readonly aliases: readonly ConsoleLegacyAliasPath[]
  readonly owner: string
  readonly availability: ConsolePageAvailability
  readonly searchPolicy: ConsoleSearchPolicy
  readonly layoutMode: ConsoleLayoutMode
}

export interface StandalonePageDef {
  readonly pageId: StandaloneRouteId
  readonly path: '/setup' | '/login'
  readonly title: string
  readonly searchPolicy: ConsoleSearchPolicy
}

export interface ConsoleNavRegistry {
  readonly groups: readonly ConsoleNavGroupDef[]
  readonly standalone: readonly StandalonePageDef[]
  readonly pages: readonly ConsolePageDef[]
  /**
   * 过渡开关：在 C04 完成统一调用日志改造前为 `true`，保留 `/logs` 下的旧「日志管理」标签与
   * `/logs/tasks` 过渡子视图；C04 交付后置为 `false`，`/logs` 定名为「调用日志」且 `/logs/tasks`
   * 转为带筛选映射的只读兼容重定向别名，不再出现在命令面板或导航层级中。
   */
  readonly legacyLogsSubrouteActive: boolean
}

export interface VisibleSidebarItem {
  readonly pageId: ConsolePageId
  readonly to: ConsolePrimaryPath
  readonly label: string
  readonly icon: ConsoleIconKey
  readonly order: number
}

export interface VisibleSidebarGroup {
  readonly id: ConsoleNavGroupId
  readonly label: string
  readonly order: number
  readonly items: readonly VisibleSidebarItem[]
}

export interface CommandPaletteNavEntry {
  readonly id: string
  readonly pageId: ConsolePageId | 'image-tasks'
  readonly to: ConsoleKnownNavPath
  readonly label: string
  readonly subtitle: string
  readonly keywords: string
  readonly icon: ConsoleIconKey
  readonly group: ConsoleNavGroupId
}

export interface ConsoleBreadcrumbSegment {
  readonly label: string
  readonly to?: ConsolePrimaryPath
}

export interface LegacyPathMappingRecord {
  readonly legacyPath: ConsoleAllKnownPath
  readonly kind: 'standalone' | 'primary' | 'subroute' | 'alias' | 'legacy-tasks'
  readonly ownerPageId: ConsolePageId | StandaloneRouteId
  readonly targetPath: ConsoleAllKnownPath
  readonly owner: string
}

/** 固定 5 个视觉分组（不可点击、不可折叠，顺序冻结）。 */
export const CONSOLE_NAV_GROUPS: readonly ConsoleNavGroupDef[] = [
  { id: 'monitoring', order: 10, label: '监控' },
  { id: 'resources', order: 20, label: '资源' },
  { id: 'media', order: 30, label: '图片' },
  { id: 'operations', order: 40, label: '运维' },
  { id: 'system', order: 50, label: '系统' },
] as const

export const STANDALONE_CONSOLE_PAGES: readonly StandalonePageDef[] = [
  { pageId: 'setup', path: '/setup', title: '首次安装', searchPolicy: 'none' },
  {
    pageId: 'login',
    path: '/login',
    title: '管理员登录',
    searchPolicy: 'login-redirect',
  },
] as const

/**
 * V1 完整 5 组 13 项静态页面定义。
 * C08 阶段已开放全部 5 组 13 项（在 C07 基础上开放 `/docs` 接口文档），全部 13 项一级页面与 22 条历史路径映射悉数就位。
 * 同时保持 `legacyLogsSubrouteActive: false`，`/logs` 正式定名为「调用日志」且 `/logs/tasks` 转为带参数映射的只读兼容重定向别名。
 */
export const CANONICAL_CONSOLE_PAGES = [
  {
    pageId: 'overview',
    group: 'monitoring',
    order: 10,
    title: '概览',
    subtitle: '号池健康、调用趋势与渠道余额总览',
    keywords: 'overview home dashboard 首页 仪表盘 统计 概览 /',
    icon: 'layout-dashboard',
    path: '/',
    subRoutes: [],
    aliases: [],
    owner: 'C01/C09',
    availability: 'available',
    searchPolicy: 'none',
    layoutMode: 'scroll',
  },
  {
    pageId: 'monitor',
    group: 'monitoring',
    order: 20,
    title: '实时监控',
    subtitle: '活跃请求、阶段耗时与慢调用观察',
    keywords: 'monitor realtime latency 实时 监控 延迟 阶段 /monitor',
    icon: 'activity',
    path: '/monitor',
    subRoutes: [],
    aliases: [],
    owner: 'C01/C04',
    availability: 'available',
    searchPolicy: 'none',
    layoutMode: 'scroll',
  },
  {
    pageId: 'accounts',
    group: 'resources',
    order: 30,
    title: '账号管理',
    subtitle: '账号池状态、分组、冷却与额度探测',
    keywords: 'accounts pool quota cooldown 账号 号池 分组 探活 /accounts',
    icon: 'users',
    path: '/accounts',
    subRoutes: [],
    aliases: [],
    owner: 'C02',
    availability: 'available',
    searchPolicy: 'accounts',
    layoutMode: 'fixed-list',
  },
  {
    pageId: 'keys',
    group: 'resources',
    order: 40,
    title: 'API 密钥',
    subtitle: '独立应用密钥、渠道授权与访问策略',
    keywords: 'keys api token secret 密钥 令牌 鉴权 /keys',
    icon: 'key-round',
    path: '/keys',
    subRoutes: [],
    aliases: [],
    owner: 'C03/C04',
    availability: 'available',
    searchPolicy: 'keys',
    layoutMode: 'fixed-list',
  },
  {
    pageId: 'proxy',
    group: 'resources',
    order: 50,
    title: '代理管理',
    subtitle: '代理配置、代理组与出口运行态',
    keywords: 'proxy group profile egress 代理 代理组 出口 /proxy',
    icon: 'network',
    path: '/proxy',
    subRoutes: [],
    aliases: [],
    owner: 'C03',
    availability: 'available',
    searchPolicy: 'none',
    layoutMode: 'scroll',
  },
  {
    pageId: 'gallery',
    group: 'media',
    order: 60,
    title: '图片管理',
    subtitle: '私图图库、标签维护、灯箱与来源定位',
    transitionalSubtitle: '私图图库、标签维护与多副本存储运维',
    keywords: 'gallery images tags lightbox 图库 图片 标签 灯箱 /gallery',
    transitionalKeywords:
      'gallery images storage webdav 图库 图片 副本 存储 /gallery',
    icon: 'images',
    path: '/gallery',
    subRoutes: [],
    aliases: [],
    owner: 'C05',
    availability: 'available',
    searchPolicy: 'gallery',
    layoutMode: 'fixed-list',
  },
  {
    pageId: 'storage',
    group: 'media',
    order: 70,
    title: '存储管理',
    subtitle: '存储节点配置、同步队列、核验与保留清理',
    keywords: 'storage webdav sync retention 存储 节点 同步 队列 清理 核验 /storage',
    icon: 'hard-drive',
    path: '/storage',
    subRoutes: [
      {
        path: '/storage/sync',
        title: '同步队列',
        searchPolicy: 'storage-sync',
        layoutMode: 'scroll',
      },
      {
        path: '/storage/maintenance',
        title: '清理与核验',
        searchPolicy: 'none',
        layoutMode: 'scroll',
      },
    ],
    aliases: ['/settings/storage'],
    owner: 'C05',
    availability: 'available',
    searchPolicy: 'none',
    layoutMode: 'scroll',
  },
  {
    pageId: 'calls',
    group: 'operations',
    order: 80,
    title: '调用日志',
    transitionalTitle: '日志管理',
    subtitle: '外部 API 调用记录、阶段链路与产物关联',
    transitionalSubtitle: '系统调用日志与内存运行日志窗口',
    keywords: 'logs calls trace api 调用日志 请求 链路 追踪 /logs',
    transitionalKeywords: 'logs system runtime 日志 系统日志 运行日志 /logs',
    icon: 'file-text',
    path: '/logs',
    subRoutes: [],
    aliases: [],
    owner: 'C04',
    availability: 'available',
    searchPolicy: 'logs',
    layoutMode: 'fixed-list',
  },
  {
    pageId: 'operations',
    group: 'operations',
    order: 90,
    title: '任务日志',
    subtitle: '管理员批量作业与全站操作审计历史',
    keywords: 'task-logs operations audit jobs 任务日志 审计 作业 批次 /task-logs',
    icon: 'clipboard-list',
    path: '/task-logs',
    subRoutes: [],
    aliases: [],
    owner: 'C03',
    availability: 'available',
    searchPolicy: 'task-logs',
    layoutMode: 'fixed-list',
  },
  {
    pageId: 'diagnostics',
    group: 'operations',
    order: 100,
    title: '单图检测',
    subtitle: '管理员单图诊断与待核验记录裁决',
    keywords: 'debug diagnostics pending verify 单图 检测 诊断 核验 /debug',
    icon: 'flask-conical',
    path: '/debug',
    subRoutes: [],
    aliases: [],
    owner: 'C04',
    availability: 'available',
    searchPolicy: 'none',
    layoutMode: 'scroll',
  },
  {
    pageId: 'settings',
    group: 'system',
    order: 110,
    title: '系统设置',
    subtitle: '基础配置、渠道参数、接口接入、错误映射与全局访问控制',
    keywords: 'settings config channels security 系统设置 配置 渠道 安全 访问控制 /settings',
    icon: 'settings',
    path: '/settings',
    defaultCanonicalPath: '/settings/basic',
    subRoutes: [
      {
        path: '/settings/basic',
        title: '基础配置',
        searchPolicy: 'none',
        layoutMode: 'scroll',
      },
      {
        path: '/settings/channels/chatgpt',
        title: 'ChatGPT 渠道',
        searchPolicy: 'none',
        layoutMode: 'scroll',
      },
      {
        path: '/settings/channels/vivify',
        title: 'Vivify 渠道',
        searchPolicy: 'none',
        layoutMode: 'scroll',
      },
      {
        path: '/settings/channels/igly',
        title: 'igly 渠道',
        searchPolicy: 'none',
        layoutMode: 'scroll',
      },
      {
        path: '/settings/api-docs',
        title: '接口接入',
        searchPolicy: 'none',
        layoutMode: 'scroll',
      },
      {
        path: '/settings/image-errors',
        title: '图片错误提示',
        searchPolicy: 'none',
        layoutMode: 'scroll',
      },
      {
        path: '/settings/security',
        title: '访问控制',
        searchPolicy: 'none',
        layoutMode: 'scroll',
      },
    ],
    aliases: [],
    owner: 'C06',
    availability: 'available',
    searchPolicy: 'none',
    layoutMode: 'scroll',
  },
  {
    pageId: 'backups',
    group: 'system',
    order: 120,
    title: '备份恢复',
    subtitle: '跨库逻辑备份归档、上传下载、预检与受控恢复',
    keywords: 'backups restore archive r2 备份 恢复 归档 /backups',
    icon: 'archive-restore',
    path: '/backups',
    subRoutes: [],
    aliases: ['/settings/backup'],
    owner: 'C07',
    availability: 'available',
    searchPolicy: 'none',
    layoutMode: 'scroll',
  },
  {
    pageId: 'docs',
    group: 'system',
    order: 130,
    title: '接口文档',
    subtitle: '三条公开图片业务接口说明、授权与安全示例',
    keywords: 'docs api guide curl models images 接口文档 文档 示例 /docs',
    icon: 'book-open',
    path: '/docs',
    subRoutes: [],
    aliases: [],
    owner: 'C08',
    availability: 'available',
    searchPolicy: 'none',
    layoutMode: 'scroll',
  },
] as const satisfies readonly ConsolePageDef[]

/**
 * 供 `router.ts` 在编译期与 TanStack Router `FileRouteTypes['fullPaths']` 对齐断言的窄化联合类型（D1）。
 */
export type AvailableCanonicalPrimaryPath = Extract<
  (typeof CANONICAL_CONSOLE_PAGES)[number],
  { readonly availability: 'available' }
>['path']

/** 旧版 22 条完整路径映射清单（2 壳外 + 10 顶级 + 1 `/logs/tasks` + 9 `/settings/*`），供兼容与审计核对。 */
export const LEGACY_22_PATH_MAPPINGS: readonly LegacyPathMappingRecord[] = [
  // 2 壳外
  { legacyPath: '/setup', kind: 'standalone', ownerPageId: 'setup', targetPath: '/setup', owner: 'C01' },
  { legacyPath: '/login', kind: 'standalone', ownerPageId: 'login', targetPath: '/login', owner: 'C01' },
  // 10 原顶级
  { legacyPath: '/', kind: 'primary', ownerPageId: 'overview', targetPath: '/', owner: 'C01/C09' },
  { legacyPath: '/monitor', kind: 'primary', ownerPageId: 'monitor', targetPath: '/monitor', owner: 'C01/C04' },
  { legacyPath: '/accounts', kind: 'primary', ownerPageId: 'accounts', targetPath: '/accounts', owner: 'C02' },
  { legacyPath: '/keys', kind: 'primary', ownerPageId: 'keys', targetPath: '/keys', owner: 'C03/C04' },
  { legacyPath: '/logs', kind: 'primary', ownerPageId: 'calls', targetPath: '/logs', owner: 'C04' },
  { legacyPath: '/gallery', kind: 'primary', ownerPageId: 'gallery', targetPath: '/gallery', owner: 'C05' },
  { legacyPath: '/proxy', kind: 'primary', ownerPageId: 'proxy', targetPath: '/proxy', owner: 'C03' },
  { legacyPath: '/settings', kind: 'primary', ownerPageId: 'settings', targetPath: '/settings/basic', owner: 'C06' },
  { legacyPath: '/debug', kind: 'primary', ownerPageId: 'diagnostics', targetPath: '/debug', owner: 'C04' },
  { legacyPath: '/docs', kind: 'primary', ownerPageId: 'docs', targetPath: '/docs', owner: 'C08' },
  // 1 旧图片任务子路
  { legacyPath: '/logs/tasks', kind: 'legacy-tasks', ownerPageId: 'calls', targetPath: '/logs', owner: 'C04' },
  // 9 旧设置子路
  { legacyPath: '/settings/basic', kind: 'subroute', ownerPageId: 'settings', targetPath: '/settings/basic', owner: 'C06' },
  { legacyPath: '/settings/channels/chatgpt', kind: 'subroute', ownerPageId: 'settings', targetPath: '/settings/channels/chatgpt', owner: 'C06' },
  { legacyPath: '/settings/channels/vivify', kind: 'subroute', ownerPageId: 'settings', targetPath: '/settings/channels/vivify', owner: 'C06' },
  { legacyPath: '/settings/channels/igly', kind: 'subroute', ownerPageId: 'settings', targetPath: '/settings/channels/igly', owner: 'C06' },
  { legacyPath: '/settings/api-docs', kind: 'subroute', ownerPageId: 'settings', targetPath: '/settings/api-docs', owner: 'C06' },
  { legacyPath: '/settings/image-errors', kind: 'subroute', ownerPageId: 'settings', targetPath: '/settings/image-errors', owner: 'C06' },
  { legacyPath: '/settings/storage', kind: 'alias', ownerPageId: 'storage', targetPath: '/storage', owner: 'C05' },
  { legacyPath: '/settings/backup', kind: 'alias', ownerPageId: 'backups', targetPath: '/backups', owner: 'C07' },
  { legacyPath: '/settings/security', kind: 'subroute', ownerPageId: 'settings', targetPath: '/settings/security', owner: 'C06' },
] as const

/** 运行期当前生效的静态注册表（随 C03–C08 按域交付渐进开放，不暴露未交付空壳）。 */
export const ACTIVE_CONSOLE_NAV_REGISTRY: ConsoleNavRegistry = {
  groups: CONSOLE_NAV_GROUPS,
  standalone: STANDALONE_CONSOLE_PAGES,
  pages: CANONICAL_CONSOLE_PAGES,
  legacyLogsSubrouteActive: false,
}

export interface CreateConsoleNavRegistryOptions {
  readonly availabilityOverrides?: Partial<
    Record<ConsolePageId, ConsolePageAvailability>
  >
  readonly legacyLogsSubrouteActive?: boolean
}

/**
 * 构造自定义可用性集合的静态注册表（供 A01/A02 验证“部分未交付”与“全 13 项开放”两种状态）。
 */
export function createConsoleNavRegistry(
  options?: CreateConsoleNavRegistryOptions,
): ConsoleNavRegistry {
  const overrides = options?.availabilityOverrides ?? {}
  return {
    groups: CONSOLE_NAV_GROUPS,
    standalone: STANDALONE_CONSOLE_PAGES,
    pages: CANONICAL_CONSOLE_PAGES.map((page) => {
      const nextAvailability = overrides[page.pageId]
      return nextAvailability ? { ...page, availability: nextAvailability } : page
    }),
    legacyLogsSubrouteActive:
      options?.legacyLogsSubrouteActive ??
      ACTIVE_CONSOLE_NAV_REGISTRY.legacyLogsSubrouteActive,
  }
}

/** 构造全部 5 组 13 项已开放、旧日志过渡已退场的最终态注册表（纯静态，供验收测试）。 */
export function createFullV1ConsoleNavRegistry(): ConsoleNavRegistry {
  const allAvailable: Partial<Record<ConsolePageId, ConsolePageAvailability>> = {}
  for (const page of CANONICAL_CONSOLE_PAGES) {
    allAvailable[page.pageId] = 'available'
  }
  return createConsoleNavRegistry({
    availabilityOverrides: allAvailable,
    legacyLogsSubrouteActive: false,
  })
}

export function normalizeLookupPath(pathname: string): string {
  const trimmed = String(pathname || '').trim()
  if (!trimmed.startsWith('/')) return ''
  return trimmed.length > 1 && trimmed.endsWith('/')
    ? trimmed.slice(0, -1)
    : trimmed
}

export function getPageDefById(
  pageId: ConsolePageId,
  registry: ConsoleNavRegistry = ACTIVE_CONSOLE_NAV_REGISTRY,
): ConsolePageDef | undefined {
  return registry.pages.find((page) => page.pageId === pageId)
}

export function isPageAvailable(
  pageId: ConsolePageId,
  registry: ConsoleNavRegistry = ACTIVE_CONSOLE_NAV_REGISTRY,
): boolean {
  return getPageDefById(pageId, registry)?.availability === 'available'
}

export function getEffectivePageTitle(
  page: ConsolePageDef,
  registry: ConsoleNavRegistry = ACTIVE_CONSOLE_NAV_REGISTRY,
): string {
  if (
    page.pageId === 'calls' &&
    registry.legacyLogsSubrouteActive &&
    page.transitionalTitle
  ) {
    return page.transitionalTitle
  }
  return page.title
}

function getEffectivePageSubtitle(
  page: ConsolePageDef,
  registry: ConsoleNavRegistry,
): string {
  if (
    page.pageId === 'calls' &&
    registry.legacyLogsSubrouteActive &&
    page.transitionalSubtitle
  ) {
    return page.transitionalSubtitle
  }
  if (
    page.pageId === 'gallery' &&
    !isPageAvailable('storage', registry) &&
    page.transitionalSubtitle
  ) {
    return page.transitionalSubtitle
  }
  return page.subtitle
}

function getEffectivePageKeywords(
  page: ConsolePageDef,
  registry: ConsoleNavRegistry,
): string {
  if (
    page.pageId === 'calls' &&
    registry.legacyLogsSubrouteActive &&
    page.transitionalKeywords
  ) {
    return page.transitionalKeywords
  }
  if (
    page.pageId === 'gallery' &&
    !isPageAvailable('storage', registry) &&
    page.transitionalKeywords
  ) {
    return page.transitionalKeywords
  }
  return page.keywords
}

/**
 * 返回当前已交付页面的可见侧栏分组（按 `order` 冻结顺序；空分组自动隐藏，避免空标题或死入口）。
 */
export function getVisibleSidebarGroups(
  registry: ConsoleNavRegistry = ACTIVE_CONSOLE_NAV_REGISTRY,
): readonly VisibleSidebarGroup[] {
  const sortedGroups = [...registry.groups].sort((a, b) => a.order - b.order)
  const out: VisibleSidebarGroup[] = []
  for (const group of sortedGroups) {
    const items = registry.pages
      .filter(
        (page) => page.group === group.id && page.availability === 'available',
      )
      .sort((a, b) => a.order - b.order)
      .map<VisibleSidebarItem>((page) => ({
        pageId: page.pageId,
        to: page.path,
        label: getEffectivePageTitle(page, registry),
        icon: page.icon,
        order: page.order,
      }))
    if (items.length > 0) {
      out.push({
        id: group.id,
        label: group.label,
        order: group.order,
        items,
      })
    }
  }
  return out
}

export function getVisibleSidebarItems(
  registry: ConsoleNavRegistry = ACTIVE_CONSOLE_NAV_REGISTRY,
): readonly VisibleSidebarItem[] {
  return getVisibleSidebarGroups(registry).flatMap((group) => group.items)
}

/**
 * 命令面板页面导航条目（与侧栏共享同一可用性裁剪规则；仅过渡期内保留 `/logs/tasks`）。
 */
export function getCommandPaletteNavEntries(
  registry: ConsoleNavRegistry = ACTIVE_CONSOLE_NAV_REGISTRY,
): readonly CommandPaletteNavEntry[] {
  const entries: CommandPaletteNavEntry[] = []
  const sortedGroups = [...registry.groups].sort((a, b) => a.order - b.order)
  for (const group of sortedGroups) {
    const groupPages = registry.pages
      .filter(
        (page) => page.group === group.id && page.availability === 'available',
      )
      .sort((a, b) => a.order - b.order)
    for (const page of groupPages) {
      entries.push({
        id: `nav:${page.path}`,
        pageId: page.pageId,
        to: page.path,
        label: getEffectivePageTitle(page, registry),
        subtitle: getEffectivePageSubtitle(page, registry),
        keywords: getEffectivePageKeywords(page, registry),
        icon: page.icon,
        group: page.group,
      })
      if (page.pageId === 'calls' && registry.legacyLogsSubrouteActive) {
        entries.push({
          id: 'nav:/logs/tasks',
          pageId: 'image-tasks',
          to: '/logs/tasks',
          label: '图片任务',
          subtitle: '生图任务追踪、计量结算与恢复状态',
          keywords: 'tasks image-tasks logs 图片任务 任务 追踪 恢复 /logs/tasks',
          icon: 'list-checks',
          group: page.group,
        })
      }
    }
  }
  return entries
}

/**
 * 将任意当前路径（含子路由、过渡 `/logs/tasks`）解析到对应的一级导航页面定义。
 */
export function resolveActiveNavPage(
  currentPath: string,
  registry: ConsoleNavRegistry = ACTIVE_CONSOLE_NAV_REGISTRY,
): ConsolePageDef | null {
  const normalized = normalizeLookupPath(currentPath)
  if (!normalized) return null

  if (normalized === '/logs/tasks') {
    const callsPage = getPageDefById('calls', registry)
    return callsPage && callsPage.availability === 'available'
      ? callsPage
      : null
  }

  for (const page of registry.pages) {
    if (page.availability !== 'available') continue
    if (page.path === normalized) return page
    if (page.subRoutes.some((sub) => sub.path === normalized)) return page
  }

  return null
}

/**
 * 判断当前路径在桌面端是否采用固定列表壳（表体内部滚动、底部分页常驻视口底边）。
 */
export function isFixedListConsolePath(
  currentPath: string,
  registry: ConsoleNavRegistry = ACTIVE_CONSOLE_NAV_REGISTRY,
): boolean {
  const normalized = normalizeLookupPath(currentPath)
  if (!normalized) return false
  if (normalized === '/logs/tasks' && registry.legacyLogsSubrouteActive) {
    return isPageAvailable('calls', registry)
  }
  for (const page of registry.pages) {
    if (page.availability !== 'available') continue
    if (page.path === normalized) {
      return page.layoutMode === 'fixed-list'
    }
    const sub = page.subRoutes.find((item) => item.path === normalized)
    if (sub) {
      return (sub.layoutMode ?? page.layoutMode) === 'fixed-list'
    }
  }
  return false
}

/**
 * 统一解析顶栏层级面包屑（共享同一注册表，避免 ConsoleShell 硬编码路径分支）。
 */
export function resolveConsoleBreadcrumbs(
  currentPath: string,
  pageTitle: string,
  registry: ConsoleNavRegistry = ACTIVE_CONSOLE_NAV_REGISTRY,
): readonly ConsoleBreadcrumbSegment[] {
  const normalized = normalizeLookupPath(currentPath)
  const activePage = resolveActiveNavPage(normalized, registry)
  if (!activePage) {
    return [{ label: pageTitle }]
  }

  const groupLabel =
    registry.groups.find((group) => group.id === activePage.group)?.label ?? ''
  const effectiveTitle = getEffectivePageTitle(activePage, registry)

  // 过渡期 `/logs` 与 `/logs/tasks` 保持三级面包屑「运维 > 日志管理 > 系统日志/运行日志/图片任务」
  if (activePage.pageId === 'calls' && registry.legacyLogsSubrouteActive) {
    if (normalized === '/logs/tasks') {
      return [
        { label: groupLabel },
        { label: effectiveTitle, to: '/logs' },
        { label: '图片任务' },
      ]
    }
    const trimmed = pageTitle.trim()
    const leaf =
      !trimmed || trimmed === effectiveTitle ? '系统日志' : trimmed
    return [
      { label: groupLabel },
      { label: effectiveTitle, to: '/logs' },
      { label: leaf },
    ]
  }

  // 内部子路由（如 `/settings/channels/chatgpt`、`/storage/sync`）：三级面包屑「分组 > 一级页 > 子视图」
  const matchedSub = activePage.subRoutes.find((sub) => sub.path === normalized)
  if (matchedSub) {
    return [
      { label: groupLabel },
      { label: effectiveTitle, to: activePage.path },
      { label: matchedSub.title },
    ]
  }

  // 多 Tab 单页（如 `/debug` 下「待核验」）若当前标题异于一级名称，末段反映当前激活子视图
  const trimmed = pageTitle.trim()
  if (trimmed && trimmed !== effectiveTitle) {
    return [
      { label: groupLabel },
      { label: effectiveTitle, to: activePage.path },
      { label: trimmed },
    ]
  }

  return [{ label: groupLabel }, { label: effectiveTitle }]
}

export interface ResolvedRegistryPath {
  readonly status: 'available' | 'pending' | 'unknown'
  readonly kind: 'standalone' | 'page' | 'subroute' | 'alias' | 'legacy-tasks' | 'unknown'
  readonly pageId?: ConsoleRouteId
  readonly canonicalPath: string
  readonly searchPolicy: ConsoleSearchPolicy
  readonly redirectedFromAlias: boolean
  readonly legacyTasksToCallsAlias: boolean
  readonly owner?: string
  readonly pendingTitle?: string
}

/**
 * 依据给定注册表解析规范化应用路径（不含挂载前缀与 query）：
 * - 壳外路由 `/setup`、`/login`；
 * - 已开放一级页面与内部子路由（`/settings` 在 C06 开放后自动规范为 `/settings/basic`）；
 * - 过渡期 `/logs/tasks` 保持独立子视图；C04 开放后自动作为只读兼容别名映射至 `/logs`；
 * - 别名 `/settings/storage` -> `/storage`、`/settings/backup` -> `/backups` 仅在目标页已开放时生效；
 * - 未开放页面或别名返回 `status: 'pending'`，由上层安全回落 `/`，绝不开放空壳路由或产生重定向环。
 */
export function resolveRegistryPath(
  rawPathname: string,
  registry: ConsoleNavRegistry = ACTIVE_CONSOLE_NAV_REGISTRY,
): ResolvedRegistryPath {
  const normalized = normalizeLookupPath(rawPathname)
  if (!normalized) {
    return {
      status: 'unknown',
      kind: 'unknown',
      canonicalPath: '/',
      searchPolicy: 'none',
      redirectedFromAlias: false,
      legacyTasksToCallsAlias: false,
    }
  }

  const standalone = registry.standalone.find((item) => item.path === normalized)
  if (standalone) {
    return {
      status: 'available',
      kind: 'standalone',
      pageId: standalone.pageId,
      canonicalPath: standalone.path,
      searchPolicy: standalone.searchPolicy,
      redirectedFromAlias: false,
      legacyTasksToCallsAlias: false,
    }
  }

  // `/logs/tasks` 过渡子视图 / C04 后兼容重定向至 `/logs`
  if (normalized === '/logs/tasks') {
    const callsPage = getPageDefById('calls', registry)
    if (!callsPage || callsPage.availability !== 'available') {
      return {
        status: 'pending',
        kind: 'legacy-tasks',
        pageId: 'calls',
        canonicalPath: '/',
        searchPolicy: 'none',
        redirectedFromAlias: false,
        legacyTasksToCallsAlias: false,
        owner: callsPage?.owner ?? 'C04',
        pendingTitle: '图片任务',
      }
    }
    if (registry.legacyLogsSubrouteActive) {
      return {
        status: 'available',
        kind: 'legacy-tasks',
        pageId: 'image-tasks',
        canonicalPath: '/logs/tasks',
        searchPolicy: 'image-tasks',
        redirectedFromAlias: false,
        legacyTasksToCallsAlias: false,
      }
    }
    return {
      status: 'available',
      kind: 'alias',
      pageId: 'calls',
      canonicalPath: '/logs',
      searchPolicy: 'logs',
      redirectedFromAlias: true,
      legacyTasksToCallsAlias: true,
    }
  }

  for (const page of registry.pages) {
    if (page.path === normalized) {
      if (page.availability !== 'available') {
        return {
          status: 'pending',
          kind: 'page',
          pageId: page.pageId,
          canonicalPath: '/',
          searchPolicy: 'none',
          redirectedFromAlias: false,
          legacyTasksToCallsAlias: false,
          owner: page.owner,
          pendingTitle: page.title,
        }
      }
      const canonical = page.defaultCanonicalPath ?? page.path
      return {
        status: 'available',
        kind: canonical !== page.path ? 'alias' : 'page',
        pageId: page.pageId,
        canonicalPath: canonical,
        searchPolicy: page.searchPolicy,
        redirectedFromAlias: canonical !== page.path,
        legacyTasksToCallsAlias: false,
      }
    }

    const matchedSub = page.subRoutes.find((sub) => sub.path === normalized)
    if (matchedSub) {
      if (page.availability !== 'available') {
        return {
          status: 'pending',
          kind: 'subroute',
          pageId: page.pageId,
          canonicalPath: '/',
          searchPolicy: 'none',
          redirectedFromAlias: false,
          legacyTasksToCallsAlias: false,
          owner: page.owner,
          pendingTitle: `${page.title} · ${matchedSub.title}`,
        }
      }
      return {
        status: 'available',
        kind: 'subroute',
        pageId: page.pageId,
        canonicalPath: matchedSub.path,
        searchPolicy: matchedSub.searchPolicy,
        redirectedFromAlias: false,
        legacyTasksToCallsAlias: false,
      }
    }

    if (page.aliases.includes(normalized as ConsoleLegacyAliasPath)) {
      if (page.availability !== 'available') {
        return {
          status: 'pending',
          kind: 'alias',
          pageId: page.pageId,
          canonicalPath: '/',
          searchPolicy: 'none',
          redirectedFromAlias: false,
          legacyTasksToCallsAlias: false,
          owner: page.owner,
          pendingTitle: page.title,
        }
      }
      const canonical = page.defaultCanonicalPath ?? page.path
      return {
        status: 'available',
        kind: 'alias',
        pageId: page.pageId,
        canonicalPath: canonical,
        searchPolicy: page.searchPolicy,
        redirectedFromAlias: true,
        legacyTasksToCallsAlias: false,
      }
    }
  }

  return {
    status: 'unknown',
    kind: 'unknown',
    canonicalPath: '/',
    searchPolicy: 'none',
    redirectedFromAlias: false,
    legacyTasksToCallsAlias: false,
  }
}

/**
 * 判断路径是否为当前注册表下已注册且允许渲染（含壳外与已开放子路由/别名）的合法路径。
 * 供 `__root.tsx` 替换硬编码 `KNOWN_CONSOLE_PATHS` 集合使用。
 */
export function isRegisteredConsolePath(
  rawPathname: string,
  registry: ConsoleNavRegistry = ACTIVE_CONSOLE_NAV_REGISTRY,
): boolean {
  return resolveRegistryPath(rawPathname, registry).status === 'available'
}

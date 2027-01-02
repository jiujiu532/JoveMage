import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import {
  ACTIVE_CONSOLE_NAV_REGISTRY,
  CANONICAL_CONSOLE_PAGES,
  CONSOLE_ICON_MAP,
  CONSOLE_NAV_GROUPS,
  LEGACY_22_PATH_MAPPINGS,
  createConsoleNavRegistry,
  createFullV1ConsoleNavRegistry,
  getCommandPaletteNavEntries,
  getVisibleSidebarGroups,
  getVisibleSidebarItems,
  isFixedListConsolePath,
  isRegisteredConsolePath,
  resolveActiveNavPage,
  resolveConsoleBreadcrumbs,
  resolveRegistryPath,
} from './navRegistry'

const __dirname = path.dirname(fileURLToPath(import.meta.url))

describe('C01 统一导航与页面静态注册表（A01 / A02）', () => {
  it('冻结 5 个视觉分组与 13 个一级页面顺序，且所有图标、pageId、路径唯一无冲突', () => {
    expect(CONSOLE_NAV_GROUPS.map((g) => [g.id, g.label])).toEqual([
      ['monitoring', '监控'],
      ['resources', '资源'],
      ['media', '图片'],
      ['operations', '运维'],
      ['system', '系统'],
    ])

    expect(CANONICAL_CONSOLE_PAGES).toHaveLength(13)
    const full = createFullV1ConsoleNavRegistry()
    const fullGroups = getVisibleSidebarGroups(full)
    expect(
      fullGroups.map((g) => ({
        group: g.label,
        items: g.items.map((item) => [item.pageId, item.label, item.to]),
      })),
    ).toEqual([
      {
        group: '监控',
        items: [
          ['overview', '概览', '/'],
          ['monitor', '实时监控', '/monitor'],
        ],
      },
      {
        group: '资源',
        items: [
          ['accounts', '账号管理', '/accounts'],
          ['keys', 'API 密钥', '/keys'],
          ['proxy', '代理管理', '/proxy'],
        ],
      },
      {
        group: '图片',
        items: [
          ['gallery', '图片管理', '/gallery'],
          ['storage', '存储管理', '/storage'],
        ],
      },
      {
        group: '运维',
        items: [
          ['calls', '调用日志', '/logs'],
          ['operations', '任务日志', '/task-logs'],
          ['diagnostics', '单图检测', '/debug'],
        ],
      },
      {
        group: '系统',
        items: [
          ['settings', '系统设置', '/settings'],
          ['backups', '备份恢复', '/backups'],
          ['docs', '接口文档', '/docs'],
        ],
      },
    ])

    const allPageIds = new Set(CANONICAL_CONSOLE_PAGES.map((p) => p.pageId))
    const allPaths = new Set(CANONICAL_CONSOLE_PAGES.map((p) => p.path))
    expect(allPageIds.size).toBe(13)
    expect(allPaths.size).toBe(13)

    for (const page of CANONICAL_CONSOLE_PAGES) {
      expect(CONSOLE_ICON_MAP[page.icon]).toBeDefined()
    }
  })

  it('当前交付注册表全部 5 组 13 页已开放，且部分交付裁剪机制仍能自动隐藏未开放项与空分组', () => {
    const groups = getVisibleSidebarGroups(ACTIVE_CONSOLE_NAV_REGISTRY)
    expect(groups.map((g) => g.label)).toEqual(['监控', '资源', '图片', '运维', '系统'])
    const systemGroup = groups.find((g) => g.id === 'system')
    expect(systemGroup?.items.map((i) => i.to)).toEqual([
      '/settings',
      '/backups',
      '/docs',
    ])

    const visibleItems = getVisibleSidebarItems(ACTIVE_CONSOLE_NAV_REGISTRY)
    expect(visibleItems.map((i) => i.to)).toEqual([
      '/',
      '/monitor',
      '/accounts',
      '/keys',
      '/proxy',
      '/gallery',
      '/storage',
      '/logs',
      '/task-logs',
      '/debug',
      '/settings',
      '/backups',
      '/docs',
    ])

    // C08 开放 /docs 后，全部 5 组 13 个一级页面全部开放
    expect(visibleItems.find((i) => i.to === '/logs')?.label).toBe('调用日志')
    expect(visibleItems.find((i) => i.to === '/storage')?.label).toBe('存储管理')
    expect(visibleItems.find((i) => i.to === '/settings')?.label).toBe('系统设置')
    expect(visibleItems.find((i) => i.to === '/backups')?.label).toBe('备份恢复')
    expect(visibleItems.find((i) => i.to === '/docs')?.label).toBe('接口文档')
    const cmdEntries = getCommandPaletteNavEntries(ACTIVE_CONSOLE_NAV_REGISTRY)
    expect(cmdEntries).toHaveLength(13)
    expect(cmdEntries.map((e) => e.to)).not.toContain('/logs/tasks')
    expect(cmdEntries.map((e) => e.to)).toContain('/logs')
    expect(cmdEntries.map((e) => e.to)).toContain('/task-logs')
    expect(cmdEntries.map((e) => e.to)).toContain('/storage')
    expect(cmdEntries.map((e) => e.to)).toContain('/settings')
    expect(cmdEntries.map((e) => e.to)).toContain('/backups')
    expect(cmdEntries.map((e) => e.to)).toContain('/docs')

    // /logs/tasks 自动作为兼容别名指向 /logs
    const resolvedLegacyTasks = resolveRegistryPath(
      '/logs/tasks',
      ACTIVE_CONSOLE_NAV_REGISTRY,
    )
    expect(resolvedLegacyTasks.status).toBe('available')
    expect(resolvedLegacyTasks.canonicalPath).toBe('/logs')
    expect(resolvedLegacyTasks.redirectedFromAlias).toBe(true)
    expect(resolvedLegacyTasks.legacyTasksToCallsAlias).toBe(true)

    // /storage、/storage/sync、/storage/maintenance 与 /settings/storage 别名均已开放
    expect(
      resolveRegistryPath('/storage', ACTIVE_CONSOLE_NAV_REGISTRY).status,
    ).toBe('available')
    expect(
      resolveRegistryPath('/storage/sync', ACTIVE_CONSOLE_NAV_REGISTRY).status,
    ).toBe('available')
    expect(
      resolveRegistryPath('/storage/maintenance', ACTIVE_CONSOLE_NAV_REGISTRY)
        .status,
    ).toBe('available')
    const resolvedStorageAlias = resolveRegistryPath(
      '/settings/storage',
      ACTIVE_CONSOLE_NAV_REGISTRY,
    )
    expect(resolvedStorageAlias.status).toBe('available')
    expect(resolvedStorageAlias.canonicalPath).toBe('/storage')
    expect(resolvedStorageAlias.redirectedFromAlias).toBe(true)

    // /settings 规范化指向 /settings/basic，且 7 条设置子路由全部开放
    const resolvedSettingsRoot = resolveRegistryPath(
      '/settings',
      ACTIVE_CONSOLE_NAV_REGISTRY,
    )
    expect(resolvedSettingsRoot.status).toBe('available')
    expect(resolvedSettingsRoot.canonicalPath).toBe('/settings/basic')
    expect(resolvedSettingsRoot.redirectedFromAlias).toBe(true)
    for (const settingsSub of [
      '/settings/basic',
      '/settings/channels/chatgpt',
      '/settings/channels/vivify',
      '/settings/channels/igly',
      '/settings/api-docs',
      '/settings/image-errors',
      '/settings/security',
    ]) {
      const subRes = resolveRegistryPath(
        settingsSub,
        ACTIVE_CONSOLE_NAV_REGISTRY,
      )
      expect(subRes.status, `${settingsSub} 应开放`).toBe('available')
      expect(subRes.canonicalPath).toBe(settingsSub)
      expect(subRes.redirectedFromAlias).toBe(false)
    }

    expect(
      resolveRegistryPath('/task-logs', ACTIVE_CONSOLE_NAV_REGISTRY).status,
    ).toBe('available')
    expect(
      isRegisteredConsolePath('/task-logs', ACTIVE_CONSOLE_NAV_REGISTRY),
    ).toBe(true)

    // /backups 及旧书签 /settings/backup 在 C07 正式开放且单跳归一化
    const resolvedBackups = resolveRegistryPath(
      '/backups',
      ACTIVE_CONSOLE_NAV_REGISTRY,
    )
    expect(resolvedBackups.status).toBe('available')
    expect(resolvedBackups.canonicalPath).toBe('/backups')
    expect(resolvedBackups.redirectedFromAlias).toBe(false)

    const resolvedBackupAlias = resolveRegistryPath(
      '/settings/backup',
      ACTIVE_CONSOLE_NAV_REGISTRY,
    )
    expect(resolvedBackupAlias.status).toBe('available')
    expect(resolvedBackupAlias.canonicalPath).toBe('/backups')
    expect(resolvedBackupAlias.redirectedFromAlias).toBe(true)

    // /docs 在 C08 正式开放
    const resolvedDocs = resolveRegistryPath(
      '/docs',
      ACTIVE_CONSOLE_NAV_REGISTRY,
    )
    expect(resolvedDocs.status).toBe('available')
    expect(resolvedDocs.canonicalPath).toBe('/docs')
    expect(resolvedDocs.redirectedFromAlias).toBe(false)
    expect(isRegisteredConsolePath('/docs', ACTIVE_CONSOLE_NAV_REGISTRY)).toBe(
      true,
    )

    // 验证部分交付注册表（模拟隐藏整个系统分组）仍能正确裁剪未开放项与空分组
    const partialRegistry = createConsoleNavRegistry({
      availabilityOverrides: {
        settings: 'pending',
        backups: 'pending',
        docs: 'pending',
      },
    })
    expect(getVisibleSidebarGroups(partialRegistry).map((g) => g.id)).toEqual([
      'monitoring',
      'resources',
      'media',
      'operations',
    ])
    expect(resolveRegistryPath('/docs', partialRegistry).status).toBe('pending')
    expect(isRegisteredConsolePath('/docs', partialRegistry)).toBe(false)
  })

  it('完整开放注册表覆盖全部 22 条旧路径与新增子路由，无别名循环且日志两页独立', () => {
    expect(LEGACY_22_PATH_MAPPINGS).toHaveLength(22)
    expect(
      new Set(LEGACY_22_PATH_MAPPINGS.map((m) => m.legacyPath)).size,
    ).toBe(22)

    const full = createFullV1ConsoleNavRegistry()

    // 命令面板在全开放态仅列 13 项，不再出现 /logs/tasks、日志管理父级或运行日志
    const fullCmds = getCommandPaletteNavEntries(full)
    expect(fullCmds).toHaveLength(13)
    expect(fullCmds.map((c) => c.to)).not.toContain('/logs/tasks')
    expect(fullCmds.map((c) => c.label)).toContain('调用日志')
    expect(fullCmds.map((c) => c.label)).toContain('任务日志')
    expect(fullCmds.map((c) => c.label)).not.toContain('日志管理')

    // 逐项核对 22 条旧路径解析且无重定向循环（对结果再次解析必须为非 alias 终态）
    for (const rec of LEGACY_22_PATH_MAPPINGS) {
      const first = resolveRegistryPath(rec.legacyPath, full)
      expect(first.status, `22 路径应可用: ${rec.legacyPath}`).toBe('available')
      expect(first.canonicalPath, `目标应匹配: ${rec.legacyPath}`).toBe(
        rec.targetPath,
      )

      const second = resolveRegistryPath(first.canonicalPath, full)
      expect(second.status).toBe('available')
      expect(second.redirectedFromAlias, `不得出现别名循环: ${rec.legacyPath}`).toBe(
        false,
      )
      expect(second.canonicalPath).toBe(first.canonicalPath)
    }

    // 新增子路由 /storage/sync、/storage/maintenance 与 /task-logs 高亮及面包屑正确
    expect(resolveActiveNavPage('/storage/sync', full)?.pageId).toBe('storage')
    expect(resolveActiveNavPage('/storage/maintenance', full)?.pageId).toBe(
      'storage',
    )
    expect(resolveActiveNavPage('/settings/channels/chatgpt', full)?.pageId).toBe(
      'settings',
    )
    expect(
      resolveConsoleBreadcrumbs('/storage/sync', '同步队列', full),
    ).toEqual([
      { label: '图片' },
      { label: '存储管理', to: '/storage' },
      { label: '同步队列' },
    ])
    expect(
      resolveConsoleBreadcrumbs('/settings/security', '访问控制', full),
    ).toEqual([
      { label: '系统' },
      { label: '系统设置', to: '/settings' },
      { label: '访问控制' },
    ])
    expect(
      resolveConsoleBreadcrumbs('/task-logs', '任务日志', full),
    ).toEqual([{ label: '运维' }, { label: '任务日志' }])

    // 桌面固定列表布局归属由注册表统一驱动
    expect(isFixedListConsolePath('/accounts', full)).toBe(true)
    expect(isFixedListConsolePath('/keys', full)).toBe(true)
    expect(isFixedListConsolePath('/gallery', full)).toBe(true)
    expect(isFixedListConsolePath('/logs', full)).toBe(true)
    expect(isFixedListConsolePath('/task-logs', full)).toBe(true)
    expect(isFixedListConsolePath('/storage', full)).toBe(false)
    expect(isFixedListConsolePath('/settings/basic', full)).toBe(false)
  })

  it('C03 先于 C04 开放任务日志时，不把旧图片任务改名且两者互不混淆', () => {
    const c03Only = createConsoleNavRegistry({
      availabilityOverrides: { operations: 'available' },
      legacyLogsSubrouteActive: true,
    })

    const opsGroup = getVisibleSidebarGroups(c03Only).find(
      (g) => g.id === 'operations',
    )
    expect(opsGroup?.items.map((i) => [i.to, i.label])).toEqual([
      ['/logs', '日志管理'],
      ['/task-logs', '任务日志'],
      ['/debug', '单图检测'],
    ])
    expect(resolveRegistryPath('/logs/tasks', c03Only).canonicalPath).toBe(
      '/logs/tasks',
    )
    expect(resolveRegistryPath('/task-logs', c03Only).canonicalPath).toBe(
      '/task-logs',
    )
  })

  it('静态纯度守卫：navRegistry.ts 严禁导入业务页面、store、网络请求或浏览器存储', () => {
    const source = readFileSync(path.join(__dirname, 'navRegistry.ts'), 'utf8')
    const codeOnly = source
      .replace(/\/\*[\s\S]*?\*\//g, '')
      .replace(/\/\/.*$/gm, '')
    for (const forbidden of [
      '@/features/',
      '@/api/',
      'fetch(',
      'localStorage',
      'sessionStorage',
      'window.location',
      'useQuery',
      'useAuthSession',
    ]) {
      expect(
        codeOnly.includes(forbidden),
        `navRegistry.ts 不得依赖 ${forbidden}`,
      ).toBe(false)
    }
  })
})

import { beforeEach, describe, expect, it } from 'vitest'
import {
  parseAccountsViewPreference,
  readAccountsPageSizePreference,
  readAccountsViewPreference,
  readSidebarCollapsedPreference,
  readThemePreference,
  writeThemePreference,
} from './preferences'
import {
  getRouterBasePath,
  parseAccountsSearch,
  resolveNormalizedAccountsSearch,
  sanitizeRedirectTarget,
} from './routes'

describe('F0 路由白名单与历史偏好兼容', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  it('安全回跳仅接受受控内部路由并剔除敏感参数与重复基址前缀', () => {
    expect(sanitizeRedirectTarget('https://evil.example/accounts')).toBe('/')
    expect(sanitizeRedirectTarget('//evil.example/accounts')).toBe('/')
    expect(sanitizeRedirectTarget('javascript:alert(1)')).toBe('/')
    expect(sanitizeRedirectTarget('/login?redirect=/accounts')).toBe('/')
    expect(
      sanitizeRedirectTarget(
        '/accounts?channel=vivify&status=limited&q=secret&group=g1&password=123',
      ),
    ).toBe('/accounts?channel=vivify&status=limited')
    expect(
      sanitizeRedirectTarget(
        '/jovemage/accounts?channel=chatgpt&page=2&page_size=50',
        '/jovemage',
      ),
    ).toBe('/accounts?channel=chatgpt&page=2&page_size=50')
    expect(getRouterBasePath('/')).toBe('/')
    expect(getRouterBasePath('/jovemage/')).toBe('/jovemage')
  })

  it('账号 URL 规范化区分裸列表页长偏好与分享链接默认值', () => {
    window.localStorage.setItem('accounts-page-size', '50')

    // 裸列表读偏好 50
    const bare = resolveNormalizedAccountsSearch(parseAccountsSearch({}))
    expect(bare.needsReplace).toBe(true)
    expect(bare.normalized.page_size).toBe(50)

    // 带条件链接不改偏好，补表默认 20
    const drilled = resolveNormalizedAccountsSearch(
      parseAccountsSearch({ channel: 'vivify', status: 'limited' }),
    )
    expect(drilled.needsReplace).toBe(true)
    expect(drilled.normalized).toEqual({
      channel: 'vivify',
      status: 'limited',
      page_size: 20,
    })
    expect(readAccountsPageSizePreference()).toBe(50)
  })

  it('兼容旧键只读识别且写入仅落在 jm-f0 隔离前缀，不改写旧键', () => {
    // 新访客默认暗色
    expect(readThemePreference()).toBe('dark')

    // 预置旧键 mono-dark / single / sidebar-collapsed
    window.localStorage.setItem('theme-mode', 'mono-dark')
    window.localStorage.setItem('accounts-view-mode', 'single')
    window.localStorage.setItem('sidebar-collapsed', '1')

    expect(readThemePreference()).toBe('dark')
    expect(readSidebarCollapsedPreference()).toBe(true)
    expect(readAccountsViewPreference()).toEqual({
      view: 'cards',
      cardDensity: 'single',
      rawValue: 'single',
    })
    expect(parseAccountsViewPreference('list').view).toBe('compact')
    expect(parseAccountsViewPreference('double')).toEqual({
      view: 'cards',
      cardDensity: 'double',
      rawValue: 'double',
    })

    // 主动切换主题仅写 jm-f0:theme-mode，保留原 theme-mode 不变
    writeThemePreference('light')
    expect(readThemePreference()).toBe('light')
    expect(window.localStorage.getItem('theme-mode')).toBe('mono-dark')
    expect(window.localStorage.getItem('jm-f0:theme-mode')).toBe('light')
    expect(window.localStorage.getItem('accounts-view-mode')).toBe('single')
  })
})

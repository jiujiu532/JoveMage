import test from 'node:test'
import assert from 'node:assert/strict'
import {
  ALL_PAGE_DEFINITIONS,
  CACHED_CONSOLE_VIEW_NAMES,
  CONSOLE_TOP_PAGES,
  PAGE_BY_NAME,
  PAGE_BY_PATH,
  PATH_ALIASES,
  PRIMARY_NAV_PAGES,
  SETTINGS_PAGE_BY_TAB,
  SETTINGS_TAB_PAGES,
  STANDALONE_PAGES,
  UTILITY_NAV_PAGES,
  getConsoleLoaderByNav,
  getPageByName,
  getPageBySettingsTab,
} from '../../src/router/pages.ts'

test('pages registry has unique names, canonical paths, and settings tabs', () => {
  const names = ALL_PAGE_DEFINITIONS.map((p) => p.name)
  assert.equal(new Set(names).size, names.length, 'page names must be unique')

  const paths = ALL_PAGE_DEFINITIONS.map((p) => p.canonicalPath)
  assert.equal(new Set(paths).size, paths.length, 'canonical paths must be unique')

  assert.equal(PAGE_BY_NAME.size, ALL_PAGE_DEFINITIONS.length)
  assert.equal(PAGE_BY_PATH.size, ALL_PAGE_DEFINITIONS.length)

  assert.equal(SETTINGS_TAB_PAGES.length, 9, 'must declare all 9 settings sub-routes')
  assert.equal(SETTINGS_PAGE_BY_TAB.size, 9)

  const expectedSettingsPaths = [
    '/settings/basic',
    '/settings/channels/chatgpt',
    '/settings/channels/vivify',
    '/settings/channels/igly',
    '/settings/api-docs',
    '/settings/image-errors',
    '/settings/storage',
    '/settings/backup',
    '/settings/security',
  ]
  assert.deepEqual(
    SETTINGS_TAB_PAGES.map((p) => p.canonicalPath),
    expectedSettingsPaths,
  )

  for (const page of SETTINGS_TAB_PAGES) {
    assert.equal(page.parentNav, 'settings')
    assert.equal(page.shellKey, 'settings')
    assert.equal(page.requiresAuth, true)
    assert.equal(page.allowAsRedirect, true)
    assert.equal(getPageBySettingsTab(page.settingsTab)?.name, page.name)
  }
})

test('sidebar navigation order, keys standalone entry, and cache policy match P5 PRD', () => {
  assert.deepEqual(
    PRIMARY_NAV_PAGES.map((p) => p.canonicalPath),
    ['/', '/monitor', '/accounts', '/keys', '/logs', '/gallery', '/proxy', '/settings'],
  )
  assert.deepEqual(
    UTILITY_NAV_PAGES.map((p) => p.canonicalPath),
    ['/debug', '/docs'],
  )

  for (const page of CONSOLE_TOP_PAGES) {
    assert.equal(page.requiresAuth, true)
    assert.equal(page.layout, 'console')
    assert.equal(typeof getConsoleLoaderByNav(page.name), 'function')
  }

  for (const page of STANDALONE_PAGES) {
    assert.equal(page.requiresAuth, false)
    assert.equal(page.allowAsRedirect, false)
    assert.equal(page.layout, 'standalone')
  }

  assert.deepEqual(CACHED_CONSOLE_VIEW_NAMES, ['Dashboard'])
  assert.equal(PATH_ALIASES.get('/settings'), 'settings-basic')
  assert.equal(getPageByName('keys')?.queryPolicy, 'keys')
  assert.equal(getPageByName('accounts')?.queryPolicy, 'accounts')
  assert.equal(getPageByName('logs')?.queryPolicy, 'logs')
  assert.equal(getPageByName('gallery')?.queryPolicy, 'gallery')
})

import test from 'node:test'
import assert from 'node:assert/strict'
import {
  MAX_INT32,
  createDefaultListState,
  isRawQueryIdentical,
  isSafePageForSize,
  isValidCalendarDate,
  listStateKey,
  parseListQuery,
  searchParamsToRawQuery,
  serializeListQuery,
  stringifyCanonicalQuery,
} from '../../src/router/query.ts'

test('accounts query parses channel, status, page, page_size and handles preference rules', () => {
  // 裸列表采用用户合法偏好
  const bareWithPref = parseListQuery('accounts', {}, { preferredPageSize: 50 })
  assert.deepEqual(bareWithPref.state, {
    channel: 'all',
    status: 'all',
    page: 1,
    pageSize: 50,
  })
  assert.equal(bareWithPref.hasExplicitPageSize, false)
  assert.equal(bareWithPref.hasAnyListParam, false)
  assert.deepEqual(
    serializeListQuery('accounts', bareWithPref.state, { pageSizeMode: 'always' }),
    { page_size: '50' },
  )

  // 带条件的深链接不受个人偏好影响，使用表默认 20
  const deepLink = parseListQuery(
    'accounts',
    { channel: 'chatgpt', status: 'limited', page: '2' },
    { preferredPageSize: 100 },
  )
  assert.deepEqual(deepLink.state, {
    channel: 'chatgpt',
    status: 'limited',
    page: 2,
    pageSize: 20,
  })
  assert.equal(deepLink.hasAnyListParam, true)
  assert.equal(deepLink.hasExplicitPageSize, false)
  assert.deepEqual(
    serializeListQuery('accounts', deepLink.state, { pageSizeMode: 'always' }),
    { channel: 'chatgpt', status: 'limited', page: '2', page_size: '20' },
  )
  assert.deepEqual(
    serializeListQuery('accounts', deepLink.state, { pageSizeMode: 'preserve-explicit' }),
    { channel: 'chatgpt', status: 'limited', page: '2' },
  )

  // 显式合法 page_size 优先于偏好与默认
  const explicitSize = parseListQuery(
    'accounts',
    { channel: 'vivify', status: 'abnormal', page: '3', page_size: '100' },
    { preferredPageSize: 50 },
  )
  assert.deepEqual(explicitSize.state, {
    channel: 'vivify',
    status: 'abnormal',
    page: 3,
    pageSize: 100,
  })
  assert.equal(explicitSize.hasExplicitPageSize, true)

  // 非法值、重复数组、未知敏感字段全部安全复位并剥离
  const dirty = parseListQuery('accounts', {
    channel: ['chatgpt', 'vivify'],
    status: 'unknown',
    page: '-3',
    page_size: '999',
    email: 'secret@example.com',
    token: 'sk-secret',
  }, { preferredPageSize: 50 })
  assert.deepEqual(dirty.state, {
    channel: 'all',
    status: 'all',
    page: 1,
    pageSize: 20,
  })
  assert.equal(dirty.hadNormalizedOrDropped, true)
})

test('keys query supports enabled/disabled and 10/20/50 page sizes', () => {
  const bare = parseListQuery('keys', {})
  assert.deepEqual(bare.state, { status: 'all', page: 1, pageSize: 10 })

  const filtered = parseListQuery('keys', { status: 'enabled', page: '3', page_size: '50' })
  assert.deepEqual(filtered.state, { status: 'enabled', page: 3, pageSize: 50 })
  assert.equal(
    stringifyCanonicalQuery(serializeListQuery('keys', filtered.state, { pageSizeMode: 'always' })),
    'status=enabled&page=3&page_size=50',
  )

  const invalid = parseListQuery('keys', { status: 'active', page: '0', page_size: '25', key: 'sk-123' })
  assert.deepEqual(invalid.state, { status: 'all', page: 1, pageSize: 10 })
  assert.equal(invalid.hadNormalizedOrDropped, true)
})

test('logs query preserves type=all, rejects status=error, migrates legacy limit & camelCase dates, drops sensitive fields', () => {
  // type=all 绝不省略
  const allType = parseListQuery('logs', { type: 'all', channel: 'vivify', status: 'failed' })
  assert.deepEqual(allType.state, {
    type: 'all',
    channel: 'vivify',
    status: 'failed',
    startDate: '',
    endDate: '',
    page: 1,
    pageSize: 20,
  })
  assert.deepEqual(
    serializeListQuery('logs', allType.state, { pageSizeMode: 'always' }),
    { type: 'all', channel: 'vivify', status: 'failed', page_size: '20' },
  )

  // status=error 不是调用状态，必须复位
  const errorStatus = parseListQuery('logs', { status: 'error', channel: 'igly' })
  assert.equal(errorStatus.state.status, 'all')
  assert.equal(errorStatus.hadNormalizedOrDropped, true)

  // 旧书签 limit（命中档位）与 startDate/endDate 迁移，同时丢弃 search/account/log_id/conversation_id
  const legacy = parseListQuery('logs', {
    limit: '100',
    startDate: '2026-12-01',
    endDate: '2026-12-28',
    search: 'prompt-secret',
    account: 'user@example.com',
    conversation_id: 'conv-1',
    log_id: '42',
  })
  assert.deepEqual(legacy.state, {
    type: 'call',
    channel: 'all',
    status: 'all',
    startDate: '2026-12-01',
    endDate: '2026-12-28',
    page: 1,
    pageSize: 100,
  })
  assert.equal(legacy.hasExplicitPageSize, true)
  assert.equal(legacy.hadNormalizedOrDropped, true)

  // 非档位 limit 被忽略回落默认 20
  const badLimit = parseListQuery('logs', { limit: '15' })
  assert.equal(badLimit.state.pageSize, 20)
  assert.equal(badLimit.hasExplicitPageSize, false)

  // 显式 page_size 优先于旧 limit
  const bothSizeAndLimit = parseListQuery('logs', { page_size: '50', limit: '200' })
  assert.equal(bothSizeAndLimit.state.pageSize, 50)
})

test('gallery query and calendar date validation reject impossible or reversed dates', () => {
  assert.equal(isValidCalendarDate('2024-02-29'), true)
  assert.equal(isValidCalendarDate('2026-02-29'), false)
  assert.equal(isValidCalendarDate('2026-02-30'), false)
  assert.equal(isValidCalendarDate('2026-13-01'), false)
  assert.equal(isValidCalendarDate('2026-1-01'), false)

  // 单边日期允许
  const singleDate = parseListQuery('gallery', { channel: 'igly', start_date: '2026-12-01', page: '3' })
  assert.deepEqual(singleDate.state, {
    channel: 'igly',
    startDate: '2026-12-01',
    endDate: '',
    page: 3,
    pageSize: 24,
  })

  // 起止颠倒移除整个区间
  const reversed = parseListQuery('gallery', {
    start_date: '2026-12-28',
    end_date: '2026-12-01',
    tag: 'private-tag',
    prompt: 'secret-prompt',
  })
  assert.equal(reversed.state.startDate, '')
  assert.equal(reversed.state.endDate, '')
  assert.equal(reversed.hadNormalizedOrDropped, true)
})

test('int32 offset boundary and raw query comparison work accurately', () => {
  // pageSize=100 时，最大页码满足 (page-1)*100 + 100 <= 2147483647 → page <= 21474836
  const maxPage = Math.floor(MAX_INT32 / 100)
  assert.equal(isSafePageForSize(maxPage, 100), true)
  assert.equal(isSafePageForSize(maxPage + 1, 100), false)

  const overflow = parseListQuery('accounts', { page: String(maxPage + 1), page_size: '100' })
  assert.equal(overflow.state.page, 1)
  assert.equal(overflow.hadNormalizedOrDropped, true)

  const dup = searchParamsToRawQuery(new URLSearchParams('channel=chatgpt&channel=vivify'))
  assert.ok(Array.isArray(dup.channel))
  assert.equal(parseListQuery('accounts', dup).state.channel, 'all')

  const defaults = createDefaultListState('accounts', 20)
  assert.equal(listStateKey('accounts', defaults), 'page_size=20')
  assert.equal(isRawQueryIdentical({ page_size: '20' }, { page_size: '20' }), true)
  assert.equal(isRawQueryIdentical({ page_size: '20', extra: '1' }, { page_size: '20' }), false)
  assert.equal(isRawQueryIdentical({ page_size: ['20', '20'] }, { page_size: '20' }), false)
})

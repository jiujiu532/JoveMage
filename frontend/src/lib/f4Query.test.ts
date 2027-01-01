import { describe, expect, it } from 'vitest'
import {
  F4_MAX_INT32,
  isSafeF4PageForSize,
  isValidCalendarDate,
  parseGallerySearch,
  parseImageTagsInput,
  parseImageTasksSearch,
  parseLogsSearch,
  serializeGallerySearch,
  serializeImageTasksSearch,
  serializeLogsSearch,
  validateTaskIdDraft,
} from './f4Query'

describe('f4Query URL 查询白名单、任务号草稿与标签解析', () => {
  it('isValidCalendarDate 严格校验真实公历日期', () => {
    expect(isValidCalendarDate('2026-12-30')).toBe(true)
    expect(isValidCalendarDate('2024-02-29')).toBe(true) // 闰年
    expect(isValidCalendarDate('2025-02-29')).toBe(false) // 平年
    expect(isValidCalendarDate('2026-02-30')).toBe(false)
    expect(isValidCalendarDate('2026-04-31')).toBe(false)
    expect(isValidCalendarDate('2026-13-01')).toBe(false)
    expect(isValidCalendarDate('2026-00-10')).toBe(false)
    expect(isValidCalendarDate('2026-1-01')).toBe(false)
    expect(isValidCalendarDate('2026/12/30')).toBe(false)
    expect(isValidCalendarDate('')).toBe(false)
  })

  it('logs 查询解析与序列化：兼容旧别名、保留 type=all、拒绝逆序/重复/溢出与敏感键', () => {
    // 1. 裸列表应用合法 preferredPageSize
    const bare = parseLogsSearch({}, { preferredPageSize: 100 })
    expect(bare.state).toEqual({
      type: 'call',
      channel: 'all',
      status: 'all',
      startDate: '',
      endDate: '',
      page: 1,
      pageSize: 100,
    })
    expect(bare.hasAnyListParam).toBe(false)
    expect(bare.hasExplicitPageSize).toBe(false)
    expect(bare.hadNormalizedOrDropped).toBe(false)

    // 2. 存在任一受管列表参数（哪怕为默认值或非法值）时屏蔽偏好，回退默认 20
    const withFilter = parseLogsSearch(
      { channel: 'vivify' },
      { preferredPageSize: 200 },
    )
    expect(withFilter.hasAnyListParam).toBe(true)
    expect(withFilter.state.pageSize).toBe(20)

    const withInvalidManaged = parseLogsSearch(
      { page_size: '999' },
      { preferredPageSize: 200 },
    )
    expect(withInvalidManaged.hasAnyListParam).toBe(true)
    expect(withInvalidManaged.state.pageSize).toBe(20)
    expect(withInvalidManaged.hadNormalizedOrDropped).toBe(true)

    // 3. 兼容旧 limit / startDate / endDate，且规范键优先
    const legacy = parseLogsSearch(
      '?type=all&channel=chatgpt&status=failed&startDate=2026-12-01&endDate=2026-12-28&limit=500&page=3&search=secret',
    )
    expect(legacy.state).toEqual({
      type: 'all',
      channel: 'chatgpt',
      status: 'failed',
      startDate: '2026-12-01',
      endDate: '2026-12-28',
      page: 3,
      pageSize: 500,
    })
    expect(legacy.hasExplicitPageSize).toBe(true)
    expect(legacy.hadNormalizedOrDropped).toBe(true)

    // type=all 不省略，type=call 默认省略
    expect(serializeLogsSearch(legacy.state)).toEqual({
      type: 'all',
      channel: 'chatgpt',
      status: 'failed',
      start_date: '2026-12-01',
      end_date: '2026-12-28',
      page: '3',
      page_size: '500',
    })
    expect(
      serializeLogsSearch(
        { ...legacy.state, type: 'call', page: 1 },
        { pageSizeMode: 'preserve-explicit', includeExplicitPageSize: false },
      ),
    ).toEqual({
      channel: 'chatgpt',
      status: 'failed',
      start_date: '2026-12-01',
      end_date: '2026-12-28',
    })

    // 4. 重复键冲突丢弃 + 逆序日期清空整段区间 + int32 offset 溢出丢弃
    const maxPageFor500 = Math.floor(F4_MAX_INT32 / 500)
    expect(isSafeF4PageForSize(maxPageFor500, 500)).toBe(true)
    expect(isSafeF4PageForSize(maxPageFor500 + 1, 500)).toBe(false)

    const conflict = parseLogsSearch(
      `?channel=chatgpt&channel=vivify&status=failed&status=limited&start_date=2026-12-28&end_date=2026-12-01&page=${maxPageFor500 + 1}&page_size=500`,
    )
    expect(conflict.state).toEqual({
      type: 'call',
      channel: 'all',
      status: 'all',
      startDate: '',
      endDate: '',
      page: 1,
      pageSize: 500,
    })
    expect(conflict.hadNormalizedOrDropped).toBe(true)
  })

  it('imageTasks 查询白名单：五态有效，绝不接受或序列化 task_id / resolution_token', () => {
    const clean = parseImageTasksSearch({
      channel: 'igly',
      status: 'pending_verification',
      start_date: '2026-12-01',
      end_date: '2026-12-28',
      page: 2,
      page_size: 50,
    })
    expect(clean.state).toEqual({
      channel: 'igly',
      status: 'pending_verification',
      startDate: '2026-12-01',
      endDate: '2026-12-28',
      page: 2,
      pageSize: 50,
    })
    expect(clean.hadNormalizedOrDropped).toBe(false)
    expect(serializeImageTasksSearch(clean.state)).toEqual({
      channel: 'igly',
      status: 'pending_verification',
      start_date: '2026-12-01',
      end_date: '2026-12-28',
      page: '2',
      page_size: '50',
    })

    // 非法状态、task_id、resolution_token、旧别名与非法页长均被剔除
    const dirty = parseImageTasksSearch({
      channel: 'vivify',
      status: 'success',
      task_id: 'imgtask_SECRET',
      resolution_token: 'tok_SECRET',
      trace_id: 'tr_1',
      rel: '2026/a.png',
      startDate: '2026-12-01',
      page_size: '250',
    })
    expect(dirty.state).toEqual({
      channel: 'vivify',
      status: 'all',
      startDate: '',
      endDate: '',
      page: 1,
      pageSize: 20,
    })
    expect(dirty.hadNormalizedOrDropped).toBe(true)
    const serialized = serializeImageTasksSearch(dirty.state)
    expect(serialized).toEqual({ channel: 'vivify', page_size: '20' })
    expect('task_id' in serialized).toBe(false)
    expect('resolution_token' in serialized).toBe(false)

    // 放宽支持 200 / 500 档位（同时兼容 20 / 50 / 100）
    const expanded200 = parseImageTasksSearch({ page_size: '200' })
    expect(expanded200.state.pageSize).toBe(200)
    expect(expanded200.hadNormalizedOrDropped).toBe(false)
    const expanded500 = parseImageTasksSearch({ page_size: 500 })
    expect(expanded500.state.pageSize).toBe(500)
    expect(expanded500.hadNormalizedOrDropped).toBe(false)

    // 裸列表采纳合法偏好
    const bare = parseImageTasksSearch({}, { preferredPageSize: 100 })
    expect(bare.state.pageSize).toBe(100)
  })

  it('gallery 查询白名单：仅允许 channel/start_date/end_date/page/page_size，剔除 status/search/tag', () => {
    const bare = parseGallerySearch({}, { preferredPageSize: 48 })
    expect(bare.state).toEqual({
      channel: 'all',
      startDate: '',
      endDate: '',
      page: 1,
      pageSize: 48,
    })
    expect(bare.hasAnyListParam).toBe(false)

    const dirty = parseGallerySearch(
      '?channel=chatgpt&status=failed&search=cat&tag=anime&start_date=2026-02-30&end_date=2026-12-10&page=2&page_size=96',
      { preferredPageSize: 48 },
    )
    expect(dirty.state).toEqual({
      channel: 'chatgpt',
      startDate: '',
      endDate: '2026-12-10',
      page: 2,
      pageSize: 96,
    })
    expect(dirty.hadNormalizedOrDropped).toBe(true)
    const serialized = serializeGallerySearch(dirty.state)
    expect(serialized).toEqual({
      channel: 'chatgpt',
      end_date: '2026-12-10',
      page: '2',
      page_size: '96',
    })
    expect('status' in serialized).toBe(false)
    expect('search' in serialized).toBe(false)
    expect('tag' in serialized).toBe(false)

    // 仅含非受管未知参数（如 search）时仍按裸列表采纳偏好，并标记丢弃未知键
    const onlyUnknown = parseGallerySearch(
      { search: 'cat', tag: 'v1' },
      { preferredPageSize: 96 },
    )
    expect(onlyUnknown.hasAnyListParam).toBe(false)
    expect(onlyUnknown.hadNormalizedOrDropped).toBe(true)
    expect(onlyUnknown.state.pageSize).toBe(96)
  })

  it('parseImageTagsInput 支持英文逗号、空白、中文逗号与顿号分隔并去重保序', () => {
    expect(parseImageTagsInput('')).toEqual([])
    expect(parseImageTagsInput(' , ， 、 \t\n ')).toEqual([])
    expect(
      parseImageTagsInput('风景, 人物\n赛博，夜景、人物,  二次元\t风景'),
    ).toEqual(['风景', '人物', '赛博', '夜景', '二次元'])
  })

  it('validateTaskIdDraft 区分清空筛选与非法任务号拦截，并保持大小写精确', () => {
    expect(validateTaskIdDraft('')).toEqual({
      valid: true,
      taskId: '',
      isClear: true,
    })
    expect(validateTaskIdDraft('   ')).toEqual({
      valid: true,
      taskId: '',
      isClear: true,
    })

    expect(validateTaskIdDraft('  ImgTask_AbC:01.v2-ok  ')).toEqual({
      valid: true,
      taskId: 'ImgTask_AbC:01.v2-ok',
      isClear: false,
    })

    const badDrafts = [
      '.',
      '..',
      'a..b',
      '../secret',
      'img/123',
      'img\\123',
      'img 123',
      'img?1',
      'a'.repeat(129),
    ]
    for (const bad of badDrafts) {
      const res = validateTaskIdDraft(bad)
      expect(res.valid, `应拒绝非法任务号草稿: ${bad}`).toBe(false)
      if (!res.valid) {
        expect(res.error.length).toBeGreaterThan(0)
      }
    }
  })
})

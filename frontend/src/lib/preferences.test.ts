import { beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ALLOWED_GALLERY_PAGE_SIZES,
  ALLOWED_IMAGE_TASKS_PAGE_SIZES,
  ALLOWED_PENDING_VERIFICATIONS_PAGE_SIZES,
  ALLOWED_RUNTIME_LOGS_LIMITS,
  ALLOWED_SYSTEM_LOGS_PAGE_SIZES,
  DEFAULT_GALLERY_PAGE_SIZE,
  DEFAULT_IMAGE_TASKS_PAGE_SIZE,
  DEFAULT_PENDING_VERIFICATIONS_PAGE_SIZE,
  DEFAULT_RUNTIME_LOGS_LIMIT,
  DEFAULT_SYSTEM_LOGS_PAGE_SIZE,
  parseGalleryPageSize,
  parseImageTasksPageSize,
  parsePendingVerificationsPageSize,
  parseRuntimeLogsLimit,
  parseSystemLogsPageSize,
  readGalleryPageSizePreference,
  readImageTasksPageSizePreference,
  readPendingVerificationsPageSizePreference,
  readRuntimeLogsLimitPreference,
  readSystemLogsPageSizePreference,
  writeGalleryPageSizePreference,
  writeImageTasksPageSizePreference,
  writePendingVerificationsPageSizePreference,
  writeRuntimeLogsLimitPreference,
  writeSystemLogsPageSizePreference,
} from './preferences'

describe('preferences F4 独立分页/窗口偏好与旧键只读兼容', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  it('提供正确的默认值与严格白名单解析', () => {
    expect(ALLOWED_SYSTEM_LOGS_PAGE_SIZES).toEqual([20, 50, 100, 200, 500])
    expect(DEFAULT_SYSTEM_LOGS_PAGE_SIZE).toBe(20)
    expect(ALLOWED_RUNTIME_LOGS_LIMITS).toEqual([100, 300, 500, 1000, 2000])
    expect(DEFAULT_RUNTIME_LOGS_LIMIT).toBe(500)
    expect(ALLOWED_IMAGE_TASKS_PAGE_SIZES).toEqual([20, 50, 100, 200, 500])
    expect(DEFAULT_IMAGE_TASKS_PAGE_SIZE).toBe(20)
    expect(ALLOWED_GALLERY_PAGE_SIZES).toEqual([24, 48, 96])
    expect(DEFAULT_GALLERY_PAGE_SIZE).toBe(24)
    expect(ALLOWED_PENDING_VERIFICATIONS_PAGE_SIZES).toEqual([
      20, 50, 100, 200, 500,
    ])
    expect(DEFAULT_PENDING_VERIFICATIONS_PAGE_SIZE).toBe(50)

    expect(readSystemLogsPageSizePreference()).toBe(20)
    expect(readRuntimeLogsLimitPreference()).toBe(500)
    expect(readImageTasksPageSizePreference()).toBe(20)
    expect(readGalleryPageSizePreference()).toBe(24)
    expect(readPendingVerificationsPageSizePreference()).toBe(50)

    // 严格拒绝前导零、空白、小数与越界档位
    expect(parseSystemLogsPageSize(500)).toBe(500)
    expect(parseSystemLogsPageSize('200')).toBe(200)
    expect(parseSystemLogsPageSize('020')).toBeNull()
    expect(parseSystemLogsPageSize(' 20 ')).toBeNull()
    expect(parseSystemLogsPageSize(30)).toBeNull()
    expect(parseSystemLogsPageSize(null)).toBeNull()

    expect(parseRuntimeLogsLimit(1000)).toBe(1000)
    expect(parseRuntimeLogsLimit('2000')).toBe(2000)
    expect(parseRuntimeLogsLimit('500.5')).toBeNull()
    expect(parseRuntimeLogsLimit(250)).toBeNull()

    expect(parseImageTasksPageSize(50)).toBe(50)
    expect(parseImageTasksPageSize('100')).toBe(100)
    expect(parseImageTasksPageSize('200')).toBe(200)
    expect(parseImageTasksPageSize(500)).toBe(500)
    expect(parseImageTasksPageSize('250')).toBeNull()

    expect(parseGalleryPageSize(48)).toBe(48)
    expect(parseGalleryPageSize('96')).toBe(96)
    expect(parseGalleryPageSize('20')).toBeNull()

    expect(parsePendingVerificationsPageSize(20)).toBe(20)
    expect(parsePendingVerificationsPageSize('100')).toBe(100)
    expect(parsePendingVerificationsPageSize(200)).toBe(200)
    expect(parsePendingVerificationsPageSize('500')).toBe(500)
    expect(parsePendingVerificationsPageSize('999')).toBeNull()
  })

  it('只读回退 Vue 旧键且写入仅落在隔离前缀键，绝不覆写旧键', () => {
    window.localStorage.setItem('system-log-limit', '200')
    window.localStorage.setItem('runtime-log-limit', '1000')
    window.localStorage.setItem('gallery-page-size', '96')

    expect(readSystemLogsPageSizePreference()).toBe(200)
    expect(readRuntimeLogsLimitPreference()).toBe(1000)
    expect(readGalleryPageSizePreference()).toBe(96)

    // 写入新值后仅落在隔离前缀（jm-console:），旧键保持原值不变
    writeSystemLogsPageSizePreference(50)
    writeRuntimeLogsLimitPreference(300)
    writeGalleryPageSizePreference(48)
    writeImageTasksPageSizePreference(100)
    writePendingVerificationsPageSizePreference(20)

    expect(readSystemLogsPageSizePreference()).toBe(50)
    expect(readRuntimeLogsLimitPreference()).toBe(300)
    expect(readGalleryPageSizePreference()).toBe(48)
    expect(readImageTasksPageSizePreference()).toBe(100)
    expect(readPendingVerificationsPageSizePreference()).toBe(20)

    expect(window.localStorage.getItem('system-log-limit')).toBe('200')
    expect(window.localStorage.getItem('runtime-log-limit')).toBe('1000')
    expect(window.localStorage.getItem('gallery-page-size')).toBe('96')
    expect(window.localStorage.getItem('jm-console:system-log-limit')).toBe('50')
    expect(window.localStorage.getItem('jm-console:runtime-log-limit')).toBe('300')
    expect(window.localStorage.getItem('jm-console:gallery-page-size')).toBe('48')
    expect(window.localStorage.getItem('jm-console:image-tasks-page-size')).toBe(
      '100',
    )
    expect(
      window.localStorage.getItem('jm-console:pending-verifications-page-size'),
    ).toBe('20')
  })

  it('旧键损坏或 localStorage 受限时静默安全回落至默认值', () => {
    window.localStorage.setItem('system-log-limit', 'invalid')
    window.localStorage.setItem('runtime-log-limit', '9999')
    window.localStorage.setItem('gallery-page-size', '0')

    expect(readSystemLogsPageSizePreference()).toBe(20)
    expect(readRuntimeLogsLimitPreference()).toBe(500)
    expect(readGalleryPageSizePreference()).toBe(24)

    const getSpy = vi
      .spyOn(Storage.prototype, 'getItem')
      .mockImplementation(() => {
        throw new Error('storage blocked')
      })
    const setSpy = vi
      .spyOn(Storage.prototype, 'setItem')
      .mockImplementation(() => {
        throw new Error('storage blocked')
      })
    try {
      expect(readSystemLogsPageSizePreference()).toBe(20)
      expect(readRuntimeLogsLimitPreference()).toBe(500)
      expect(readImageTasksPageSizePreference()).toBe(20)
      expect(readGalleryPageSizePreference()).toBe(24)
      expect(readPendingVerificationsPageSizePreference()).toBe(50)
      expect(() => writeImageTasksPageSizePreference(50)).not.toThrow()
    } finally {
      getSpy.mockRestore()
      setSpy.mockRestore()
    }
  })
})

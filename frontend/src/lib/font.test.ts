import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  DEFAULT_FONT_PRESET,
  FONT_PRESETS,
  FONT_PRESET_STORAGE_KEY,
  applyFontPreset,
  initFontPreset,
  readFontPreset,
  resetFontPresetForTest,
  setFontPreset,
  useFontPreset,
} from './font'

describe('font preset store', () => {
  beforeEach(() => {
    window.localStorage.clear()
    resetFontPresetForTest()
  })

  afterEach(() => {
    vi.restoreAllMocks()
    window.localStorage.clear()
    resetFontPresetForTest()
  })

  it('提供与 fonts.css 对齐的四套字体预设及预览字族', () => {
    expect(FONT_PRESETS.map((p) => p.id)).toEqual([
      'friendly',
      'technical',
      'warm',
      'swiss',
    ])
    expect(FONT_PRESETS.map((p) => p.label)).toEqual([
      '亲和几何',
      '工程严谨',
      '暖纸中性',
      '极简精密',
    ])
    expect(FONT_PRESETS[0]?.previewFont).toBe(
      "'Plus Jakarta Sans Variable', sans-serif",
    )
    expect(FONT_PRESETS[1]?.previewFont).toBe(
      "'IBM Plex Sans Variable', 'Plus Jakarta Sans Variable', sans-serif",
    )
    expect(FONT_PRESETS[2]?.previewFont).toBe(
      "'Public Sans Variable', 'Plus Jakarta Sans Variable', sans-serif",
    )
    expect(FONT_PRESETS[3]?.previewFont).toBe(
      "'Inter Variable', 'Plus Jakarta Sans Variable', sans-serif",
    )
  })

  it('readFontPreset 默认回落 friendly，并拒绝非法或受损本地键值', () => {
    expect(readFontPreset()).toBe(DEFAULT_FONT_PRESET)

    window.localStorage.setItem(FONT_PRESET_STORAGE_KEY, 'swiss')
    expect(readFontPreset()).toBe('swiss')

    window.localStorage.setItem(FONT_PRESET_STORAGE_KEY, 'unknown-font')
    expect(readFontPreset()).toBe('friendly')

    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('storage blocked')
    })
    expect(readFontPreset()).toBe('friendly')
  })

  it('applyFontPreset 与 initFontPreset 正确写入 document.documentElement.dataset.font', () => {
    applyFontPreset('warm')
    expect(document.documentElement.dataset.font).toBe('warm')

    resetFontPresetForTest()
    expect(document.documentElement.dataset.font).toBeUndefined()

    window.localStorage.setItem(FONT_PRESET_STORAGE_KEY, 'technical')
    const resolved = initFontPreset()
    expect(resolved).toBe('technical')
    expect(document.documentElement.dataset.font).toBe('technical')
  })

  it('setFontPreset 持久化、应用到根元素并驱动 useFontPreset 订阅更新', () => {
    const { result } = renderHook(() => useFontPreset())
    expect(result.current).toBe('friendly')
    expect(document.documentElement.dataset.font).toBe('friendly')

    act(() => {
      setFontPreset('technical')
    })

    expect(result.current).toBe('technical')
    expect(window.localStorage.getItem(FONT_PRESET_STORAGE_KEY)).toBe(
      'technical',
    )
    expect(document.documentElement.dataset.font).toBe('technical')

    act(() => {
      setFontPreset('swiss')
    })

    expect(result.current).toBe('swiss')
    expect(window.localStorage.getItem(FONT_PRESET_STORAGE_KEY)).toBe('swiss')
    expect(document.documentElement.dataset.font).toBe('swiss')
  })

  it('本地存储写入异常时仍可正常切换状态并更新 DOM', () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('quota exceeded')
    })
    const { result } = renderHook(() => useFontPreset())

    act(() => {
      setFontPreset('warm')
    })

    expect(result.current).toBe('warm')
    expect(document.documentElement.dataset.font).toBe('warm')
  })
})

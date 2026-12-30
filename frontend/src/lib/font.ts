import { useSyncExternalStore } from 'react'

export type FontPreset = 'friendly' | 'technical' | 'warm' | 'swiss'

export interface FontPresetOption {
  readonly id: FontPreset
  readonly label: string
  readonly description: string
  readonly previewFont: string
}

export const DEFAULT_FONT_PRESET: FontPreset = 'friendly'

export const FONT_PRESET_STORAGE_KEY = 'jm-console:font-preset'

/** 与 frontend/src/styles/fonts.css 中 :root[data-font=...] 严格一一对应 */
export const FONT_PRESETS: readonly FontPresetOption[] = [
  {
    id: 'friendly',
    label: '亲和几何',
    description: '温和圆润，适合高频运维台账',
    previewFont: "'Plus Jakarta Sans Variable', sans-serif",
  },
  {
    id: 'technical',
    label: '工程严谨',
    description: '硬朗清晰，适合日志与参数检视',
    previewFont: "'IBM Plex Sans Variable', 'Plus Jakarta Sans Variable', sans-serif",
  },
  {
    id: 'warm',
    label: '暖纸中性',
    description: '柔和低噪，适合长时间阅读',
    previewFont: "'Public Sans Variable', 'Plus Jakarta Sans Variable', sans-serif",
  },
  {
    id: 'swiss',
    label: '极简精密',
    description: '紧凑利落，高密度精确排印',
    previewFont: "'Inter Variable', 'Plus Jakarta Sans Variable', sans-serif",
  },
] as const

const VALID_PRESETS: ReadonlySet<string> = new Set(
  FONT_PRESETS.map((item) => item.id),
)

type FontPresetListener = () => void

let currentPreset: FontPreset = DEFAULT_FONT_PRESET
let initialized = false
const listeners = new Set<FontPresetListener>()

function isFontPreset(raw: unknown): raw is FontPreset {
  return typeof raw === 'string' && VALID_PRESETS.has(raw)
}

function safeGetStorage(key: string): string | null {
  if (typeof window === 'undefined') return null
  try {
    return window.localStorage.getItem(key)
  } catch {
    return null
  }
}

function safeSetStorage(key: string, value: string): void {
  if (typeof window === 'undefined') return
  try {
    window.localStorage.setItem(key, value)
  } catch {
    // 隐私模式或存储受限时静默降级
  }
}

function notify(): void {
  listeners.forEach((fn) => fn())
}

/** 从本地持久化读取字体预设，缺失或非法值统一回落到 friendly */
export function readFontPreset(): FontPreset {
  const raw = safeGetStorage(FONT_PRESET_STORAGE_KEY)
  return isFontPreset(raw) ? raw : DEFAULT_FONT_PRESET
}

/** 将字体预设同步写入根元素 data-font 属性 */
export function applyFontPreset(preset: FontPreset): void {
  if (typeof document === 'undefined') return
  const normalized = isFontPreset(preset) ? preset : DEFAULT_FONT_PRESET
  document.documentElement.dataset.font = normalized
}

/** 启动阶段初始化字体预设（仅首次读取存储并应用到文档根元素） */
export function initFontPreset(): FontPreset {
  if (!initialized) {
    initialized = true
    currentPreset = readFontPreset()
  }
  applyFontPreset(currentPreset)
  return currentPreset
}

/** 切换字体预设：持久化写入 + 更新根元素属性 + 通知所有订阅组件 */
export function setFontPreset(preset: FontPreset): void {
  if (!initialized) {
    initFontPreset()
  }
  const next = isFontPreset(preset) ? preset : DEFAULT_FONT_PRESET
  currentPreset = next
  safeSetStorage(FONT_PRESET_STORAGE_KEY, next)
  applyFontPreset(next)
  notify()
}

export function getFontPresetSnapshot(): FontPreset {
  if (!initialized) {
    initFontPreset()
  }
  return currentPreset
}

export function subscribeFontPreset(listener: FontPresetListener): () => void {
  if (!initialized) {
    initFontPreset()
  }
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

/** React Hook：订阅当前激活字体预设 */
export function useFontPreset(): FontPreset {
  return useSyncExternalStore(
    subscribeFontPreset,
    getFontPresetSnapshot,
    () => DEFAULT_FONT_PRESET,
  )
}

/** 仅限单测隔离环境调用：清空模块初始化态与根元素 data-font */
export function resetFontPresetForTest(): void {
  initialized = false
  currentPreset = DEFAULT_FONT_PRESET
  listeners.clear()
  if (typeof document !== 'undefined') {
    delete document.documentElement.dataset.font
  }
}

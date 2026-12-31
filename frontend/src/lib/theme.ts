import { flushSync } from 'react-dom'
import {
  readThemePreference,
  writeThemePreference,
  type ThemeMode,
} from './preferences'

export type ResolvedTheme = 'dark' | 'light'

type ThemeListener = () => void

let currentMode: ThemeMode = 'dark'
let initialized = false
let systemMedia: MediaQueryList | null = null
let transitionSeq = 0
let unfreezeFrame: number | null = null
const listeners = new Set<ThemeListener>()

function prefersReducedMotion(): boolean {
  if (typeof window === 'undefined' || !window.matchMedia) return false
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches
}

function clearPendingUnfreeze(): void {
  if (unfreezeFrame !== null && typeof window !== 'undefined') {
    window.cancelAnimationFrame(unfreezeFrame)
    unfreezeFrame = null
  }
}

export function resolveTheme(mode: ThemeMode): ResolvedTheme {
  if (mode === 'light') return 'light'
  if (mode === 'dark') return 'dark'
  if (typeof window !== 'undefined' && window.matchMedia) {
    return window.matchMedia('(prefers-color-scheme: light)').matches
      ? 'light'
      : 'dark'
  }
  return 'dark'
}

function applyThemeToDocument(resolved: ResolvedTheme): void {
  if (typeof document === 'undefined') return
  const root = document.documentElement
  root.classList.toggle('dark', resolved === 'dark')
  root.dataset.theme = resolved
  root.style.colorScheme = resolved
  const meta = document.querySelector('meta[name="theme-color"]')
  if (meta) {
    meta.setAttribute('content', resolved === 'dark' ? '#0F1013' : '#EEE8DC')
  }
}

function handleSystemChange(): void {
  if (currentMode !== 'system') return
  applyThemeToDocument(resolveTheme('system'))
  notify()
}

function syncSystemListener(): void {
  if (typeof window === 'undefined' || !window.matchMedia) return
  if (currentMode === 'system') {
    if (!systemMedia) {
      systemMedia = window.matchMedia('(prefers-color-scheme: light)')
      systemMedia.addEventListener('change', handleSystemChange)
    }
  } else if (systemMedia) {
    systemMedia.removeEventListener('change', handleSystemChange)
    systemMedia = null
  }
}

function notify(): void {
  listeners.forEach((fn) => fn())
}

function applyWithFreeze(nextResolved: ResolvedTheme, seq: number): void {
  if (typeof document === 'undefined') {
    notify()
    return
  }
  const root = document.documentElement
  root.classList.add('theme-transitioning')
  applyThemeToDocument(nextResolved)
  notify()

  if (
    typeof window !== 'undefined' &&
    typeof window.requestAnimationFrame === 'function'
  ) {
    unfreezeFrame = window.requestAnimationFrame(() => {
      unfreezeFrame = null
      void root.offsetWidth
      if (seq === transitionSeq) {
        root.classList.remove('theme-transitioning')
      }
    })
  } else {
    void root.offsetWidth
    if (seq === transitionSeq) {
      root.classList.remove('theme-transitioning')
    }
  }
}

export function initTheme(): void {
  if (initialized) return
  initialized = true
  currentMode = readThemePreference()
  applyThemeToDocument(resolveTheme(currentMode))
  syncSystemListener()
}

export function resetThemeForTest(): void {
  clearPendingUnfreeze()
  if (systemMedia) {
    systemMedia.removeEventListener('change', handleSystemChange)
    systemMedia = null
  }
  if (typeof document !== 'undefined') {
    document.documentElement.classList.remove('theme-transitioning')
  }
  initialized = false
  currentMode = 'dark'
  transitionSeq = 0
}

export function getThemeSnapshot(): { mode: ThemeMode; resolved: ResolvedTheme } {
  if (!initialized) initTheme()
  return { mode: currentMode, resolved: resolveTheme(currentMode) }
}

export function subscribeTheme(listener: ThemeListener): () => void {
  if (!initialized) initTheme()
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

interface ViewTransitionLike {
  ready: Promise<void>
  finished: Promise<void>
}

export function setThemeMode(
  nextMode: ThemeMode,
  origin?: { x: number; y: number },
): void {
  if (!initialized) initTheme()
  const prevResolved = resolveTheme(currentMode)
  const nextResolved = resolveTheme(nextMode)

  currentMode = nextMode
  writeThemePreference(nextMode)
  syncSystemListener()

  // 实际解析明暗未变时直接通知，不打断分段控件或菜单交互过渡
  if (prevResolved === nextResolved) {
    applyThemeToDocument(nextResolved)
    notify()
    return
  }

  if (typeof window === 'undefined' || typeof document === 'undefined') {
    notify()
    return
  }

  const seq = ++transitionSeq
  clearPendingUnfreeze()

  const doc = document as Document & {
    startViewTransition?: (cb: () => void) => ViewTransitionLike
  }

  // 不支持 View Transitions 或用户偏好减弱动效时，以短帧冻结防止子元素乱闪
  if (typeof doc.startViewTransition !== 'function' || prefersReducedMotion()) {
    applyWithFreeze(nextResolved, seq)
    return
  }

  // 无点击坐标（如命令面板切换）时默认从视口顶部居中发起平滑扩散
  const { x, y } = origin ?? { x: window.innerWidth / 2, y: 28 }
  const endRadius =
    Math.hypot(
      Math.max(x, window.innerWidth - x),
      Math.max(y, window.innerHeight - y),
    ) * 1.04

  const root = document.documentElement
  root.classList.add('theme-transitioning')

  let transition: ViewTransitionLike
  try {
    transition = doc.startViewTransition(() => {
      flushSync(() => {
        applyThemeToDocument(nextResolved)
        notify()
      })
    })
  } catch {
    applyWithFreeze(nextResolved, seq)
    return
  }

  transition.ready
    .then(() => {
      if (seq !== transitionSeq) return
      root.animate(
        {
          clipPath: [
            `circle(0px at ${x}px ${y}px)`,
            `circle(${endRadius}px at ${x}px ${y}px)`,
          ],
        },
        {
          duration: 400,
          easing: 'cubic-bezier(0.4, 0, 0.2, 1)',
          fill: 'both',
          pseudoElement: '::view-transition-new(root)',
        },
      )
    })
    .catch(() => {
      // 忽略取消的视图过渡
    })

  transition.finished
    .catch(() => {
      // 快速连续切换可能中止前一次过渡，避免未捕获 Promise 拒绝
    })
    .finally(() => {
      if (seq === transitionSeq) {
        root.classList.remove('theme-transitioning')
      }
    })
}

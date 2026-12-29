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
const listeners = new Set<ThemeListener>()

function prefersReducedMotion(): boolean {
  if (typeof window === 'undefined' || !window.matchMedia) return false
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches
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

export function initTheme(): void {
  if (initialized) return
  initialized = true
  currentMode = readThemePreference()
  applyThemeToDocument(resolveTheme(currentMode))
  syncSystemListener()
}

export function resetThemeForTest(): void {
  if (systemMedia) {
    systemMedia.removeEventListener('change', handleSystemChange)
    systemMedia = null
  }
  initialized = false
  currentMode = 'dark'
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

  const doc = document as Document & {
    startViewTransition?: (cb: () => void) => ViewTransitionLike
  }

  const canAnimate =
    typeof doc.startViewTransition === 'function' &&
    !prefersReducedMotion() &&
    prevResolved !== nextResolved &&
    origin !== undefined

  if (!canAnimate) {
    applyThemeToDocument(nextResolved)
    notify()
    return
  }

  const { x, y } = origin
  const endRadius =
    Math.hypot(
      Math.max(x, window.innerWidth - x),
      Math.max(y, window.innerHeight - y),
    ) * 1.04

  const seq = ++transitionSeq
  document.documentElement.classList.add('theme-transitioning')
  const transition = doc.startViewTransition!(() => {
    applyThemeToDocument(nextResolved)
    notify()
  })

  transition.ready
    .then(() => {
      if (seq !== transitionSeq) return
      document.documentElement.animate(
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
        document.documentElement.classList.remove('theme-transitioning')
      }
    })
}

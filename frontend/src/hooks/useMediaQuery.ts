import { useCallback, useSyncExternalStore } from 'react'

export function useMediaQuery(query: string): boolean {
  const subscribe = useCallback(
    (onStoreChange: () => void) => {
      if (typeof window === 'undefined' || !window.matchMedia) {
        return () => {}
      }
      const mql = window.matchMedia(query)
      mql.addEventListener('change', onStoreChange)
      return () => mql.removeEventListener('change', onStoreChange)
    },
    [query],
  )

  const getSnapshot = useCallback(() => {
    if (typeof window === 'undefined' || !window.matchMedia) return false
    return window.matchMedia(query).matches
  }, [query])

  return useSyncExternalStore(subscribe, getSnapshot, () => false)
}

/** 960px 及以下切换侧栏抽屉 */
export function useIsDrawerViewport(): boolean {
  return useMediaQuery('(max-width: 960px)')
}

/** 640px 及以下切换移动卡片流与底部筛选面板 */
export function useIsMobileViewport(): boolean {
  const narrow = useMediaQuery('(max-width: 640px)')
  // 横屏高度不足以同时容纳固定区、错误提示及一行数据时，改用单画布卡片流。
  const landscape = useMediaQuery('(max-height: 400px)')
  return narrow || landscape
}

/** 641–767px 中等窄屏紧凑表格 */
export function useIsMidNarrowViewport(): boolean {
  return useMediaQuery('(min-width: 641px) and (max-width: 767px)')
}

export function usePrefersReducedMotion(): boolean {
  return useMediaQuery('(prefers-reduced-motion: reduce)')
}

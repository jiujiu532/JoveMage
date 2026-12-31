import { useEffect, useState } from 'react'

/**
 * 单层延迟骨架 Hook：仅在无缓存等待超过 delayMs（默认 150ms）后显示局部骨架，
 * 快速返回（如 30–80ms）不闪烁，结果到达于渲染期同步清零，绝不多留 1 帧旧骨架。
 */
export function useDelayedLoading(loading: boolean, delayMs = 150): boolean {
  const [visible, setVisible] = useState(false)

  if (!loading && visible) {
    setVisible(false)
  }

  useEffect(() => {
    if (!loading) return
    const timer = window.setTimeout(() => setVisible(true), delayMs)
    return () => window.clearTimeout(timer)
  }, [loading, delayMs])

  return loading && visible
}

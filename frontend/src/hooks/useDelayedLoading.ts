import { useEffect, useState } from 'react'

/**
 * 单层延迟骨架 Hook：仅在无缓存等待超过 delayMs（默认 150ms）后显示局部骨架，
 * 快速返回（如 30–80ms）不闪烁，结果到达立即撤除。
 */
export function useDelayedLoading(loading: boolean, delayMs = 150): boolean {
  const [visible, setVisible] = useState(false)

  useEffect(() => {
    const timer = window.setTimeout(
      () => {
        setVisible(loading)
      },
      loading ? delayMs : 0,
    )
    return () => {
      window.clearTimeout(timer)
    }
  }, [loading, delayMs])

  return loading && visible
}

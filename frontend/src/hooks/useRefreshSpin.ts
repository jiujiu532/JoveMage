import { useCallback, useEffect, useState } from 'react'

export interface RefreshSpinState {
  /** 用户主动点击刷新且请求尚未完成时为 true；用于禁用按钮防连点与 aria-busy。 */
  busy: boolean
  /** 仅在棘轮结束后请求仍在途时切换为持续旋转；快请求走完整单次棘轮，绝不角度跳变。 */
  spinning: boolean
  /** 主动点击后立即播放单次完整棘轮动画，结束后自动复位，绝不幽灵重播。 */
  ratcheting: boolean
  /** 每次主动点击递增，用于重触发单次棘轮 CSS 动画。 */
  ratchetKey: number
  /** 包装主动刷新点击：记录手动刷新态、触发单次棘轮并执行刷新回调。 */
  trigger: (onRefresh: () => void | Promise<unknown>) => void
  /** 绑定到图标的 onAnimationEnd，动画结束后自动复位或无缝转入持续旋转。 */
  onAnimationEnd: () => void
}

/**
 * 统一刷新按钮动效与禁用态守卫：
 * - 将「用户主动点击刷新」与「后台轮询 / 切 Tab 重取」彻底解耦，后台同步静默不闪灰；
 * - 快速请求（<520ms）完整播完单次棘轮动效，不中途截断或冻结在半圈；
 * - 慢速请求在单次棘轮（360°）结束瞬间无缝衔接持续旋转（0°），零角度跳变且全程防连点。
 */
export function useRefreshSpin(isFetching: boolean): RefreshSpinState {
  const [manual, setManual] = useState(false)
  const [sawFetching, setSawFetching] = useState(false)
  const [ratchet, setRatchet] = useState(false)
  const [ratchetKey, setRatchetKey] = useState(0)

  if (manual && isFetching && !sawFetching) {
    setSawFetching(true)
  }
  if (manual && sawFetching && !isFetching) {
    setManual(false)
    setSawFetching(false)
  }

  // 若点击刷新未真正进入 isFetching（如同步缓存或防重拦截），短延迟后复位避免锁死后续后台请求。
  useEffect(() => {
    if (!manual || isFetching) return
    const timer = window.setTimeout(() => {
      setManual(false)
      setSawFetching(false)
    }, 120)
    return () => window.clearTimeout(timer)
  }, [manual, isFetching, ratchetKey])

  const trigger = useCallback((onRefresh: () => void | Promise<unknown>) => {
    setManual(true)
    setSawFetching(false)
    setRatchet(true)
    setRatchetKey((k) => k + 1)
    void onRefresh()
  }, [])

  const onAnimationEnd = useCallback(() => {
    setRatchet(false)
  }, [])

  const busy = manual && isFetching
  const ratcheting = ratchet
  const spinning = busy && !ratcheting

  // 兜底清理：若图标在棘轮动画完成前卸载（或测试环境不派发 animationend），560ms 后按时复位。
  useEffect(() => {
    if (!ratchet) return
    const timer = window.setTimeout(() => setRatchet(false), 560)
    return () => window.clearTimeout(timer)
  }, [ratchet, ratchetKey])

  return { busy, spinning, ratcheting, ratchetKey, trigger, onAnimationEnd }
}

import { useCallback, useEffect, useMemo, useState } from 'react'

export interface DrawerPagerState {
  /** 0-based 当前记录在打开抽屉时所锁定本页序列中的位置；不在序列内时 Hook 返回 null。 */
  index: number
  total: number
  canPrev: boolean
  canNext: boolean
  goPrev: () => void
  goNext: () => void
}

export interface UseDrawerPagerOptions {
  open: boolean
  activeId: string | null | undefined
  /** 当前页已就绪的稳定有序记录 ID 列表。 */
  orderedIds: readonly string[]
  /** 切换目标记录的回调；仅更新当前目标，保持抽屉打开不重播开关动画。 */
  onSelect: (nextId: string) => void
  /** 显式禁用快捷键（例如外层已弹出确认弹窗或列表非就绪态）。 */
  shortcutDisabled?: boolean
}

const SHEET_SELECTOR =
  '[data-slot="sheet-content"], [data-slot="drawer-content"], [data-slot="result-detail-sheet"], [data-slot="read-summary-panel"]'

function dedupeIds(ids: readonly string[]): readonly string[] {
  if (ids.length === 0) return []
  if (ids.length === 1) {
    const first = ids[0]
    return first !== undefined ? [first] : []
  }
  const seen = new Set<string>()
  const next: string[] = []
  for (const id of ids) {
    if (!seen.has(id)) {
      seen.add(id)
      next.push(id)
    }
  }
  return next
}

const BLOCKING_POPOVER_SELECTOR =
  '[role="listbox"], [role="menu"], [data-slot="select-content"], [data-slot="popover-content"]'

function isElementVisibleLayer(el: Element): boolean {
  return (
    el.getAttribute('aria-hidden') !== 'true' &&
    el.getAttribute('data-state') !== 'closed' &&
    !el.hasAttribute('hidden') &&
    !el.closest('[aria-hidden="true"], [inert], [hidden]')
  )
}

function isSideDrawerElement(el: Element): boolean {
  const side = el.getAttribute('data-side')
  return side === 'right' || side === 'left' || side === 'bottom'
}

/**
 * 检测是否存在遮挡抽屉的更高层弹窗或展开中的下拉/菜单浮层，
 * 防止顶层模态弹窗、Select/Popover/Menu 打开时 Alt+↑/↓ 穿透到底层抽屉触发翻阅。
 */
function hasBlockingModalOverlay(): boolean {
  if (typeof document === 'undefined') return false

  for (const el of document.querySelectorAll('[role="alertdialog"]')) {
    if (isElementVisibleLayer(el)) return true
  }
  for (const el of document.querySelectorAll(BLOCKING_POPOVER_SELECTOR)) {
    if (isElementVisibleLayer(el)) return true
  }
  for (const el of document.querySelectorAll('[data-slot="dialog-content"]')) {
    if (
      isElementVisibleLayer(el) &&
      !isSideDrawerElement(el) &&
      !el.matches(SHEET_SELECTOR)
    ) {
      return true
    }
  }

  let visibleDialogCount = 0
  for (const el of document.querySelectorAll('[role="dialog"]')) {
    if (isElementVisibleLayer(el)) visibleDialogCount += 1
    if (visibleDialogCount > 1) return true
  }

  for (const sheet of document.querySelectorAll(SHEET_SELECTOR)) {
    if (
      sheet.getAttribute('aria-hidden') === 'true' ||
      sheet.closest('[aria-hidden="true"], [inert]')
    ) {
      return true
    }
  }
  return false
}

function isProtectedShortcutTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  const tag = target.tagName
  if (tag === 'INPUT' || tag === 'SELECT' || tag === 'TEXTAREA') return true
  if (target.isContentEditable) return true
  return Boolean(
    target.closest('[role="combobox"][aria-expanded="true"], [role="option"]'),
  )
}

/**
 * 通用抽屉本页连续翻阅原语：
 * - 打开抽屉时锁定当前页稳定有序 ID 列表，不受后台刷新重排干扰；
 * - 目标不在本页有序集合（如独立跨页深链）时返回 null，绝不臆测相邻记录；
 * - 首尾自动禁用对应方向、不跨页、不循环；
 * - 仅在顶层抽屉打开且无高层弹窗遮挡、非输入法组词期间响应 Alt+↑ / Alt+↓。
 */
export function useDrawerPager({
  open,
  activeId,
  orderedIds,
  onSelect,
  shortcutDisabled = false,
}: UseDrawerPagerOptions): DrawerPagerState | null {
  const [snapshot, setSnapshot] = useState<readonly string[] | null>(() =>
    open && orderedIds.length > 0 ? dedupeIds(orderedIds) : null,
  )

  let activeIds: readonly string[] | null = snapshot
  if (!open) {
    if (snapshot !== null) setSnapshot(null)
    activeIds = null
  } else if (snapshot === null && orderedIds.length > 0) {
    const locked = dedupeIds(orderedIds)
    setSnapshot(locked)
    activeIds = locked
  }

  const index = open && activeIds && activeId ? activeIds.indexOf(activeId) : -1
  const total = activeIds ? activeIds.length : 0
  const canPrev = index > 0
  const canNext = index >= 0 && index < total - 1

  const prevId = canPrev && activeIds ? (activeIds[index - 1] ?? null) : null
  const nextId = canNext && activeIds ? (activeIds[index + 1] ?? null) : null

  const goPrev = useCallback(() => {
    if (prevId !== null) onSelect(prevId)
  }, [onSelect, prevId])

  const goNext = useCallback(() => {
    if (nextId !== null) onSelect(nextId)
  }, [nextId, onSelect])

  useEffect(() => {
    if (!open || shortcutDisabled || index < 0) return

    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented) return
      if (!event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return
      if (event.key !== 'ArrowUp' && event.key !== 'ArrowDown') return
      if (event.isComposing || event.keyCode === 229) return
      if (isProtectedShortcutTarget(event.target)) return
      if (hasBlockingModalOverlay()) return

      event.preventDefault()
      if (event.key === 'ArrowUp') {
        if (canPrev) goPrev()
      } else if (canNext) {
        goNext()
      }
    }

    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [canNext, canPrev, goNext, goPrev, index, open, shortcutDisabled])

  return useMemo<DrawerPagerState | null>(() => {
    if (!open || index < 0 || total <= 0) return null
    return { index, total, canPrev, canNext, goPrev, goNext }
  }, [canNext, canPrev, goNext, goPrev, index, open, total])
}

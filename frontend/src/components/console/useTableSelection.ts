import { useCallback, useMemo, useState } from 'react'

export interface UseTableSelectionOptions {
  /** 当前页可见行的稳定不透明 ID 列表 */
  visibleIds: readonly string[]
  /** 筛选条件、页码、页长或会话代次拼接的复位键；变化时自动清空选择 */
  resetKey: string
}

export interface UseTableSelectionResult {
  /** 当前页内仍可见的已选 ID 只读集合 */
  selectedIds: ReadonlySet<string>
  /** 按当前 visibleIds 顺序排列的已选 ID 数组 */
  selectedList: string[]
  selectedCount: number
  allVisibleSelected: boolean
  someVisibleSelected: boolean
  isSelected: (id: string) => boolean
  /** 切换单行选中状态；支持可选显式 checked 与 Shift 区间选择 */
  toggleOne: (id: string, checked?: boolean, shiftKey?: boolean) => void
  /** 切换当前页全选 / 清空 */
  toggleAllVisible: (checked?: boolean) => void
  /** 清空全部选择 */
  clearSelection: () => void
}

const EMPTY_SET: ReadonlySet<string> = new Set<string>()

/**
 * 泛型受控当前页选择 hook（F2/F3/F4 列表共享原语）：
 * - resetKey 变化时立即归零，无需副作用延迟清理；
 * - visibleIds 变化时自动与当前可见集取交集剪枝（刷新缺行不残留幽灵选中）；
 * - 严格限于当前页，绝不伪装成跨页全选。
 */
export function useTableSelection({
  visibleIds,
  resetKey,
}: UseTableSelectionOptions): UseTableSelectionResult {
  const [state, setState] = useState<{
    scopeKey: string
    ids: Set<string>
    anchorId: string | null
  }>({
    scopeKey: resetKey,
    ids: new Set(),
    anchorId: null,
  })

  const uniqueVisibleIds = useMemo(() => {
    const seen = new Set<string>()
    const list: string[] = []
    for (const id of visibleIds) {
      if (!seen.has(id)) {
        seen.add(id)
        list.push(id)
      }
    }
    return list
  }, [visibleIds])

  const visibleSet = useMemo(
    () => new Set<string>(uniqueVisibleIds),
    [uniqueVisibleIds],
  )

  const scopedRawIds = state.scopeKey === resetKey ? state.ids : EMPTY_SET
  const scopedAnchorId = state.scopeKey === resetKey ? state.anchorId : null

  const selectedIds = useMemo<ReadonlySet<string>>(() => {
    if (scopedRawIds.size === 0 || visibleSet.size === 0) return EMPTY_SET
    const intersection = new Set<string>()
    scopedRawIds.forEach((id) => {
      if (visibleSet.has(id)) {
        intersection.add(id)
      }
    })
    return intersection
  }, [scopedRawIds, visibleSet])

  const selectedList = useMemo(
    () => uniqueVisibleIds.filter((id) => selectedIds.has(id)),
    [uniqueVisibleIds, selectedIds],
  )

  const selectedCount = selectedIds.size
  const allVisibleSelected =
    uniqueVisibleIds.length > 0 && selectedCount === uniqueVisibleIds.length
  const someVisibleSelected =
    selectedCount > 0 && selectedCount < uniqueVisibleIds.length

  const isSelected = useCallback(
    (id: string) => selectedIds.has(id),
    [selectedIds],
  )

  const clearSelection = useCallback(() => {
    setState({
      scopeKey: resetKey,
      ids: new Set(),
      anchorId: null,
    })
  }, [resetKey])

  const toggleAllVisible = useCallback(
    (checked?: boolean) => {
      const nextChecked = checked ?? !allVisibleSelected
      setState({
        scopeKey: resetKey,
        ids: nextChecked ? new Set(uniqueVisibleIds) : new Set(),
        anchorId: null,
      })
    },
    [allVisibleSelected, resetKey, uniqueVisibleIds],
  )

  const toggleOne = useCallback(
    (id: string, checked?: boolean, shiftKey = false) => {
      if (!visibleSet.has(id)) return
      const nextChecked = checked ?? !selectedIds.has(id)
      const nextIds = new Set<string>(selectedIds)

      if (shiftKey && scopedAnchorId && visibleSet.has(scopedAnchorId)) {
        const anchorIdx = uniqueVisibleIds.indexOf(scopedAnchorId)
        const currentIdx = uniqueVisibleIds.indexOf(id)
        if (anchorIdx >= 0 && currentIdx >= 0) {
          const [start, end] =
            anchorIdx < currentIdx
              ? [anchorIdx, currentIdx]
              : [currentIdx, anchorIdx]
          for (let idx = start; idx <= end; idx += 1) {
            const targetId = uniqueVisibleIds[idx]
            if (!targetId) continue
            if (nextChecked) {
              nextIds.add(targetId)
            } else {
              nextIds.delete(targetId)
            }
          }
          setState({
            scopeKey: resetKey,
            ids: nextIds,
            anchorId: scopedAnchorId,
          })
          return
        }
      }

      if (nextChecked) {
        nextIds.add(id)
      } else {
        nextIds.delete(id)
      }
      setState({
        scopeKey: resetKey,
        ids: nextIds,
        anchorId: id,
      })
    },
    [resetKey, scopedAnchorId, selectedIds, uniqueVisibleIds, visibleSet],
  )

  return {
    selectedIds,
    selectedList,
    selectedCount,
    allVisibleSelected,
    someVisibleSelected,
    isSelected,
    toggleOne,
    toggleAllVisible,
    clearSelection,
  }
}

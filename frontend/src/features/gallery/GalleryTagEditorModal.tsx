import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  CheckCircle2,
  Loader2,
  Tag,
  Trash2,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import type { GalleryImageItem } from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { parseImageTagsInput } from '@/lib/f4Query'
import { cn } from '@/lib/utils'
import { PrivateMediaImage } from '@/components/console/PrivateMediaImage'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import {
  classifyGalleryError,
  resolveSafeThumbnailMediaUrl,
  restoreModalReturnFocus,
  type GalleryWriteErrorKind,
} from './galleryHelpers'

export interface TagSaveFollowUpOutcome {
  readonly refreshFailed: boolean
  readonly refreshErrorMessage?: string
  readonly activeTagMismatched?: boolean
}

export interface GalleryTagEditorModalProps {
  open: boolean
  item: GalleryImageItem | null
  allTags: readonly string[]
  maintenanceMode?: boolean
  /** 同条件刷新失败时锁定提交，避免基于旧页快照重复写 */
  refreshLocked?: boolean
  onOpenChange: (open: boolean) => void
  /**
   * 写入成功后由父级同步卡片/灯箱标签并执行全局标签与图库随访刷新；
   * 随访刷新失败不得抛出冒充写入失败，而应返回 `{ refreshFailed: true }` 供弹窗明确提示。
   */
  onSaved: (
    rel: string,
    savedTags: string[],
  ) => Promise<TagSaveFollowUpOutcome> | TagSaveFollowUpOutcome
  onMaintenanceDetected?: () => void
}

interface TagFeedbackBanner {
  readonly tone: 'error' | 'warning' | 'success'
  readonly kind?: GalleryWriteErrorKind | 'followup_failed' | 'degraded'
  readonly title: string
  readonly message: string
}

interface TagEditorBodyProps {
  item: GalleryImageItem
  allTags: readonly string[]
  maintenanceMode: boolean
  refreshLocked: boolean
  canWrite: boolean
  onClose: () => void
  onBusyChange: (busy: boolean) => void
  onSaved: GalleryTagEditorModalProps['onSaved']
  onMaintenanceDetected?: () => void
}

function TagEditorBody({
  item,
  allTags,
  maintenanceMode,
  refreshLocked,
  canWrite,
  onClose,
  onBusyChange,
  onSaved,
  onMaintenanceDetected,
}: TagEditorBodyProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()
  const [draft, setDraft] = useState(() => item.tags.join(', '))
  const [isSaving, setIsSaving] = useState(false)
  const [outcomeUnknownLocked, setOutcomeUnknownLocked] = useState(false)
  const [feedback, setFeedback] = useState<TagFeedbackBanner | null>(null)
  const inputId = 'gallery-tag-editor-input'

  const inFlightRef = useRef(false)
  const mountedRef = useRef(true)
  const abortRef = useRef<AbortController | null>(null)
  const sessionEpochRef = useRef(session.sessionEpoch)

  useEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
  }, [session.sessionEpoch])

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      abortRef.current?.abort()
      abortRef.current = null
      onBusyChange(false)
    }
  }, [onBusyChange])

  const parsedTags = useMemo(() => parseImageTagsInput(draft), [draft])
  const parsedTagSet = useMemo(() => new Set(parsedTags), [parsedTags])

  const cleanRel = item.rel.trim()
  const thumbInfo = useMemo(
    () =>
      resolveSafeThumbnailMediaUrl(item.thumbnailUrl, item.url, item.rel),
    [item.thumbnailUrl, item.url, item.rel],
  )

  const followUpFailedLocked = feedback?.kind === 'followup_failed'
  const writeDisabled =
    !canWrite ||
    !cleanRel ||
    maintenanceMode ||
    refreshLocked ||
    isSaving ||
    outcomeUnknownLocked ||
    followUpFailedLocked

  const toggleSuggestedTag = useCallback((tag: string) => {
    setFeedback(null)
    setDraft((prev) => {
      const current = parseImageTagsInput(prev)
      const next = current.includes(tag)
        ? current.filter((t) => t !== tag)
        : [...current, tag]
      return next.join(', ')
    })
  }, [])

  const removeDraftTag = useCallback((tag: string) => {
    setFeedback(null)
    setDraft((prev) =>
      parseImageTagsInput(prev)
        .filter((t) => t !== tag)
        .join(', '),
    )
  }, [])

  const submitTags = useCallback(
    async (targetTags: string[], mode: 'replace' | 'clear') => {
      if (
        inFlightRef.current ||
        !canWrite ||
        typeof dataSource.updateGalleryImageTags !== 'function' ||
        !cleanRel ||
        maintenanceMode ||
        refreshLocked ||
        outcomeUnknownLocked ||
        followUpFailedLocked
      ) {
        return
      }

      inFlightRef.current = true
      setIsSaving(true)
      onBusyChange(true)
      setFeedback(null)

      const startEpoch = sessionEpochRef.current
      abortRef.current?.abort()
      const controller = new AbortController()
      abortRef.current = controller

      try {
        // 严格全量替换（不伪造 expectedGeneration；清空传 tags: []）
        const result = await dataSource.updateGalleryImageTags(
          {
            path: cleanRel,
            tags: targetTags,
          },
          controller.signal,
        )

        if (
          !mountedRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        const effectiveTags = Array.isArray(result.tags)
          ? result.tags
          : targetTags
        setDraft(effectiveTags.join(', '))

        let followUp: TagSaveFollowUpOutcome = { refreshFailed: false }
        try {
          followUp = await onSaved(cleanRel, effectiveTags)
        } catch {
          followUp = {
            refreshFailed: true,
            refreshErrorMessage: '刷新标签或图库列表失败，请手动刷新核对。',
          }
        }

        if (
          !mountedRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        const actionLabel = mode === 'clear' ? '已清空该图全部标签' : '单图标签已保存'

        if (followUp.refreshFailed) {
          setFeedback({
            tone: 'warning',
            kind: 'followup_failed',
            title: `${actionLabel}，但随访刷新失败`,
            message:
              followUp.refreshErrorMessage ??
              '服务端已成功保存标签，但随后刷新标签筛选或图库列表失败。请手动刷新页面核对，切勿重复提交保存。',
          })
          toast.warning(`${actionLabel}，但列表/标签刷新失败，请手动刷新`)
          return
        }

        if (result.degraded) {
          toast.warning(
            `${actionLabel}（存储写入处于降级模式，建议稍后刷新复核）`,
          )
        } else if (followUp.activeTagMismatched) {
          toast.success(`${actionLabel}，已按当前标签筛选刷新列表`)
        } else {
          toast.success(actionLabel)
        }

        onClose()
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        const classified = classifyGalleryError(
          err,
          '保存单图标签失败，请稍后重试。',
        )

        if (classified.kind === 'maintenance') {
          onMaintenanceDetected?.()
          setFeedback({
            tone: 'warning',
            kind: 'maintenance',
            title: '系统处于维护模式（503 maintenance_mode）',
            message: classified.message,
          })
          return
        }

        if (classified.kind === 'outcome_unknown') {
          setOutcomeUnknownLocked(true)
          setFeedback({
            tone: 'warning',
            kind: 'outcome_unknown',
            title: '标签写入结果未知，请勿直接重发',
            message:
              '网络中断或响应格式异常，无法确认服务端是否已保存本次标签更改。请先关闭弹窗并手动刷新图库核实当前标签，切勿盲目重发。',
          })
          return
        }

        const titleByKind: Record<GalleryWriteErrorKind, string> = {
          not_found: '图片记录不存在（404）',
          conflict: '标签写入冲突（409）',
          payload_too_large: '标签内容超限（413）',
          validation: '标签格式校验未通过',
          maintenance: '系统处于维护模式',
          outcome_unknown: '写入结果未知',
          generic: '保存标签失败',
        }

        setFeedback({
          tone: 'error',
          kind: classified.kind,
          title: titleByKind[classified.kind],
          message: classified.message,
        })
      } finally {
        if (abortRef.current === controller) {
          abortRef.current = null
        }
        inFlightRef.current = false
        if (mountedRef.current) {
          setIsSaving(false)
          onBusyChange(false)
        }
      }
    },
    [
      auth,
      canWrite,
      cleanRel,
      dataSource,
      followUpFailedLocked,
      maintenanceMode,
      onBusyChange,
      onClose,
      onMaintenanceDetected,
      onSaved,
      outcomeUnknownLocked,
      refreshLocked,
    ],
  )

  return (
    <div className="space-y-4">
      <div className="space-y-1 pr-7">
        <DialogTitle className="flex items-center gap-2">
          <Tag className="size-4 text-[var(--primary)]" aria-hidden="true" />
          <span>编辑单图标签</span>
        </DialogTitle>
        <DialogDescription className="text-[12.5px] leading-relaxed">
          仅更新当前图片的标签集合（全量替换，不影响其他图片，不提供全局删标签操作）。支持英文逗号、空格、中文逗号或顿号分隔并自动去重。
        </DialogDescription>
      </div>

      {/* 目标图片摘要 */}
      <div className="flex items-center gap-3 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/70 p-2.5">
        <PrivateMediaImage
          src={thumbInfo.src}
          fallbackLogicalPath={thumbInfo.fallbackLogicalPath || null}
          kind="thumbnail"
          lazy={false}
          disabled={!thumbInfo.src && !thumbInfo.fallbackLogicalPath}
          disabledLabel="无合法缩略图地址"
          alt={item.name || item.rel}
          className="size-14 shrink-0 rounded-lg border border-[var(--border)]"
          imgClassName="object-cover"
        />
        <div className="min-w-0 flex-1 space-y-0.5">
          <p
            className="truncate text-[13px] font-medium text-[var(--foreground)]"
            title={item.name || item.rel}
          >
            {item.name || item.filename || item.rel}
          </p>
          <p
            className={cn(
              'truncate text-[11.5px] text-[var(--muted-foreground)]',
              item.rel && 'font-mono-tech',
            )}
            title={item.rel}
          >
            {item.rel || '缺少相对路径 rel'}
          </p>
          <p className="text-[11px] text-[var(--subtle-foreground)]">
            当前已保存 {item.tags.length} 个标签
          </p>
        </div>
      </div>

      {maintenanceMode && (
        <div
          role="alert"
          className="flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/60 px-3 py-2 text-[12px] text-[var(--foreground)]"
        >
          <AlertTriangle
            className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
            aria-hidden="true"
          />
          <span>
            系统当前处于维护模式（503 maintenance_mode），已禁止修改图片标签。
          </span>
        </div>
      )}

      {refreshLocked && !followUpFailedLocked && (
        <div
          role="alert"
          className="flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/60 px-3 py-2 text-[12px] text-[var(--foreground)]"
        >
          <AlertTriangle
            className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
            aria-hidden="true"
          />
          <span>
            图库当前页刷新失败，快照已陈旧，已锁定标签编辑；请关闭后刷新恢复再操作。
          </span>
        </div>
      )}

      {feedback && (
        <div
          role={feedback.tone === 'error' ? 'alert' : 'status'}
          className={cn(
            'flex items-start gap-2 rounded-lg border px-3 py-2.5 text-[12px] leading-relaxed',
            feedback.tone === 'error' &&
              'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/70 text-[var(--foreground)]',
            feedback.tone === 'warning' &&
              'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/60 text-[var(--foreground)]',
            feedback.tone === 'success' &&
              'border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/60 text-[var(--foreground)]',
          )}
        >
          {feedback.tone === 'success' ? (
            <CheckCircle2
              className="mt-0.5 size-4 shrink-0 text-[var(--status-normal)]"
              aria-hidden="true"
            />
          ) : (
            <AlertTriangle
              className={cn(
                'mt-0.5 size-4 shrink-0',
                feedback.tone === 'error'
                  ? 'text-[var(--status-abnormal)]'
                  : 'text-[var(--status-limited)]',
              )}
              aria-hidden="true"
            />
          )}
          <div className="min-w-0 space-y-0.5">
            <p className="font-semibold">{feedback.title}</p>
            <p className="text-[var(--muted-foreground)]">{feedback.message}</p>
          </div>
        </div>
      )}

      {/* 标签输入 */}
      <div className="space-y-2">
        <label
          htmlFor={inputId}
          className="block text-[12.5px] font-medium text-[var(--foreground)]"
        >
          标签输入
        </label>
        <Input
          id={inputId}
          value={draft}
          disabled={writeDisabled}
          placeholder="例如：海报, 人物，产品、竖图（留空提交可清空全部标签）"
          autoComplete="off"
          onChange={(event) => {
            setDraft(event.target.value)
            if (
              feedback &&
              feedback.kind !== 'outcome_unknown' &&
              feedback.kind !== 'followup_failed'
            ) {
              setFeedback(null)
            }
          }}
          onKeyDown={(event) => {
            if (event.key === 'Enter' && !writeDisabled) {
              event.preventDefault()
              void submitTags(parsedTags, 'replace')
            }
          }}
        />

        {/* 实时切分预览 */}
        <div className="space-y-1.5">
          <div className="flex items-center justify-between text-[11.5px] text-[var(--muted-foreground)]">
            <span>将提交的标签（已自动去重保序）</span>
            <span className="num-tabular">{parsedTags.length} 个</span>
          </div>
          {parsedTags.length > 0 ? (
            <div className="flex flex-wrap gap-1.5">
              {parsedTags.map((tag) => (
                <Badge
                  key={tag}
                  variant="primary"
                  className="max-w-full gap-1 pr-1"
                >
                  <span className="truncate">{tag}</span>
                  <button
                    type="button"
                    aria-label={`移除草稿标签 ${tag}`}
                    disabled={writeDisabled}
                    onClick={() => removeDraftTag(tag)}
                    className="inline-flex size-4 items-center justify-center rounded hover:bg-[var(--hover)] disabled:opacity-40 cursor-pointer"
                  >
                    <X className="size-3" aria-hidden="true" />
                  </button>
                </Badge>
              ))}
            </div>
          ) : (
            <p className="rounded-lg border border-dashed border-[var(--border)] px-2.5 py-1.5 text-[11.5px] text-[var(--muted-foreground)]">
              当前草稿为空；保存后将清空该图片的全部标签（提交空集合 []）。
            </p>
          )}
        </div>
      </div>

      {/* 已有图库标签快捷点选（仅切换当前图片草稿，绝不提供全局删除） */}
      {allTags.length > 0 && (
        <div className="space-y-1.5">
          <p className="text-[11.5px] text-[var(--muted-foreground)]">
            快捷点选已有图库标签（仅作用于当前图片）
          </p>
          <div className="console-scroll flex max-h-28 flex-wrap gap-1.5 overflow-y-auto rounded-lg border border-[var(--border)] bg-[var(--canvas)]/50 p-2">
            {allTags.map((tag) => {
              const selected = parsedTagSet.has(tag)
              return (
                <button
                  key={tag}
                  type="button"
                  disabled={writeDisabled}
                  aria-pressed={selected}
                  onClick={() => toggleSuggestedTag(tag)}
                  className={cn(
                    'inline-flex h-6 items-center rounded-md border px-2 text-[11.5px] transition-colors cursor-pointer disabled:cursor-not-allowed disabled:opacity-50',
                    selected
                      ? 'border-[var(--primary-soft-border)] bg-[var(--primary-soft)] font-medium text-[var(--primary-text)]'
                      : 'border-[var(--border)] bg-[var(--card)] text-[var(--muted-foreground)] hover:border-[var(--border-strong)] hover:text-[var(--foreground)]',
                  )}
                >
                  {tag}
                </button>
              )
            })}
          </div>
        </div>
      )}

      {/* 底部操作栏：支持一键清空全部标签 + 保存全量替换 */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border)] pt-3">
        <Button
          variant="outline"
          size="sm"
          disabled={writeDisabled}
          onClick={() => void submitTags([], 'clear')}
          className="text-[var(--status-abnormal)] hover:border-[var(--status-abnormal-border)] hover:bg-[var(--status-abnormal-bg)]/50"
        >
          <Trash2 className="size-3.5" aria-hidden="true" />
          <span>清空全部标签</span>
        </Button>

        <div className="flex items-center gap-2">
          <Button
            variant="ghost"
            size="sm"
            disabled={isSaving}
            onClick={onClose}
          >
            {feedback?.kind === 'followup_failed' || outcomeUnknownLocked
              ? '关闭并刷新核对'
              : '取消'}
          </Button>
          <Button
            variant="primary"
            size="sm"
            disabled={writeDisabled}
            aria-busy={isSaving}
            onClick={() => void submitTags(parsedTags, 'replace')}
          >
            {isSaving && (
              <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
            )}
            <span>{isSaving ? '保存中…' : '保存标签'}</span>
          </Button>
        </div>
      </div>
    </div>
  )
}

/**
 * 图库单图标签编辑弹窗：
 * - 仅允许对真实非空 `rel` 的当前页完整图库对象进行单图标签全量替换或一键清空（`[]`）；
 * - 严禁提供全局删标签（`DELETE /api/images/tags/{tag}`）入口；
 * - 遵循 Esc 仅关闭顶层弹窗并安全回焦原触发控件。
 */
export function GalleryTagEditorModal({
  open,
  item,
  allTags,
  maintenanceMode = false,
  refreshLocked = false,
  onOpenChange,
  onSaved,
  onMaintenanceDetected,
}: GalleryTagEditorModalProps) {
  const { dataSource } = useConsoleServices()
  const [isBusy, setIsBusy] = useState(false)
  const returnFocusRef = useRef<HTMLElement | null>(null)
  const wasOpenRef = useRef(false)
  const handledCloseFocusRef = useRef(false)

  const canWrite = typeof dataSource.updateGalleryImageTags === 'function'

  const effectiveOpen = open && item !== null

  useEffect(() => {
    if (effectiveOpen) {
      wasOpenRef.current = true
      handledCloseFocusRef.current = false
      return
    }
    if (wasOpenRef.current) {
      wasOpenRef.current = false
      if (!handledCloseFocusRef.current) {
        handledCloseFocusRef.current = true
        const target = returnFocusRef.current
        returnFocusRef.current = null
        restoreModalReturnFocus(target)
      }
    }
  }, [effectiveOpen])

  const handleOpenChange = useCallback(
    (nextOpen: boolean) => {
      if (!nextOpen && isBusy) return
      onOpenChange(nextOpen)
    },
    [isBusy, onOpenChange],
  )

  return (
    <Dialog open={effectiveOpen} onOpenChange={handleOpenChange}>
      <DialogContent
        side="center"
        hideCloseButton={isBusy}
        onOpenAutoFocus={(event) => {
          const active = document.activeElement
          const contentEl = event.currentTarget
          if (
            active instanceof HTMLElement &&
            active !== document.body &&
            !(contentEl instanceof HTMLElement && contentEl.contains(active))
          ) {
            returnFocusRef.current = active
          }
        }}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          handledCloseFocusRef.current = true
          const target = returnFocusRef.current
          returnFocusRef.current = null
          restoreModalReturnFocus(target)
        }}
        onEscapeKeyDown={(event) => {
          if (isBusy) event.preventDefault()
        }}
        onPointerDownOutside={(event) => {
          if (isBusy) event.preventDefault()
        }}
        onInteractOutside={(event) => {
          if (isBusy) event.preventDefault()
        }}
        className="max-h-[90dvh] w-[min(520px,calc(100vw-24px))] overflow-y-auto console-scroll"
      >
        {item && (
          <TagEditorBody
            key={item.rel}
            item={item}
            allTags={allTags}
            maintenanceMode={maintenanceMode}
            refreshLocked={refreshLocked}
            canWrite={canWrite}
            onClose={() => handleOpenChange(false)}
            onBusyChange={setIsBusy}
            onSaved={onSaved}
            onMaintenanceDetected={onMaintenanceDetected}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

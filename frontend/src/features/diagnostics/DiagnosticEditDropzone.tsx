import * as React from 'react'
import {
  AlertCircle,
  ArrowDown,
  ArrowUp,
  ArrowUpToLine,
  CheckCircle2,
  ImagePlus,
  Layers,
  Loader2,
  Trash2,
  Upload,
} from 'lucide-react'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  DIAGNOSTIC_ALLOWED_IMAGE_MIME_TYPES,
  DIAGNOSTIC_MAX_EDIT_IMAGES,
  DIAGNOSTIC_MAX_MULTIPART_BODY_BYTES,
  DIAGNOSTIC_MAX_SINGLE_IMAGE_BYTES,
  DIAGNOSTIC_MAX_TOTAL_IMAGE_BYTES,
  type DiagnosticValidationIssue,
} from '@/lib/diagnosticValidation'
import { cn } from '@/lib/utils'
import {
  formatFileBytes,
  type DiagnosticLocalFileItem,
} from './diagnosticsHelpers'

export interface DiagnosticEditDropzoneProps {
  images: readonly DiagnosticLocalFileItem[]
  mask: DiagnosticLocalFileItem | null
  disabled?: boolean
  validationErrors: readonly DiagnosticValidationIssue[]
  totalImageBytes: number
  estimatedMultipartBytes: number
  onAddImages: (files: File[]) => void
  onRemoveImage: (localId: string) => void
  onMoveImage: (fromIndex: number, toIndex: number) => void
  onClearImages: () => void
  onSetMask: (file: File | null) => void
}

const ACCEPT_ATTR = DIAGNOSTIC_ALLOWED_IMAGE_MIME_TYPES.join(',')

/**
 * 单图诊断多参考图有序投放区与首图蒙版独立槽（仅 ChatGPT edit 模式使用）：
 * - 支持键盘聚焦、Enter/Space 触发与拖拽上传；
 * - 参考图顺序严格保留并支持上移、下移、置顶与删除（首图 #1 作为蒙版尺寸基准）；
 * - 实时展示文件体积、像素尺寸与前置校验错误，不写入全局缓存或持久化存储。
 */
export function DiagnosticEditDropzone({
  images,
  mask,
  disabled = false,
  validationErrors,
  totalImageBytes,
  estimatedMultipartBytes,
  onAddImages,
  onRemoveImage,
  onMoveImage,
  onClearImages,
  onSetMask,
}: DiagnosticEditDropzoneProps) {
  const imageInputRef = React.useRef<HTMLInputElement | null>(null)
  const maskInputRef = React.useRef<HTMLInputElement | null>(null)
  const [draggingImages, setDraggingImages] = React.useState(false)
  const [draggingMask, setDraggingMask] = React.useState(false)

  const imageErrorsByIndex = React.useMemo(() => {
    const map = new Map<number, DiagnosticValidationIssue[]>()
    for (const issue of validationErrors) {
      if (issue.field === 'images' && typeof issue.index === 'number') {
        const list = map.get(issue.index) ?? []
        list.push(issue)
        map.set(issue.index, list)
      }
    }
    return map
  }, [validationErrors])

  const aggregateImageErrors = React.useMemo(
    () =>
      validationErrors.filter(
        (issue) => issue.field === 'images' && issue.index === undefined,
      ),
    [validationErrors],
  )

  const maskErrors = React.useMemo(
    () => validationErrors.filter((issue) => issue.field === 'mask'),
    [validationErrors],
  )

  const primaryImage = images[0] ?? null
  const maskMatchesPrimary = Boolean(
    mask &&
      !mask.probing &&
      !mask.decodeError &&
      mask.width &&
      mask.height &&
      primaryImage &&
      !primaryImage.probing &&
      !primaryImage.decodeError &&
      primaryImage.width === mask.width &&
      primaryImage.height === mask.height,
  )

  const openImagePicker = () => {
    if (disabled) return
    imageInputRef.current?.click()
  }

  const openMaskPicker = () => {
    if (disabled) return
    maskInputRef.current?.click()
  }

  const handleImageKeyDown = (event: React.KeyboardEvent<HTMLDivElement>) => {
    if (disabled) return
    if (event.key === 'Enter' || event.key === ' ') {
      event.preventDefault()
      openImagePicker()
    }
  }

  const handleMaskKeyDown = (event: React.KeyboardEvent<HTMLDivElement>) => {
    if (disabled) return
    if (event.key === 'Enter' || event.key === ' ') {
      event.preventDefault()
      openMaskPicker()
    }
  }

  const handleImageInputChange = (
    event: React.ChangeEvent<HTMLInputElement>,
  ) => {
    const files = Array.from(event.target.files ?? [])
    // 允许重复选择同一路径文件
    event.target.value = ''
    if (files.length > 0) {
      onAddImages(files)
    }
  }

  const handleMaskInputChange = (
    event: React.ChangeEvent<HTMLInputElement>,
  ) => {
    const file = event.target.files?.[0] ?? null
    event.target.value = ''
    if (file) {
      onSetMask(file)
    }
  }

  const handleImageDrop = (event: React.DragEvent<HTMLDivElement>) => {
    event.preventDefault()
    setDraggingImages(false)
    if (disabled) return
    const files = Array.from(event.dataTransfer.files ?? [])
    if (files.length > 0) {
      onAddImages(files)
    }
  }

  const handleMaskDrop = (event: React.DragEvent<HTMLDivElement>) => {
    event.preventDefault()
    setDraggingMask(false)
    if (disabled) return
    const file = event.dataTransfer.files?.[0] ?? null
    if (file) {
      onSetMask(file)
    }
  }

  return (
    <div
      aria-label="参考图与蒙版编辑文件区"
      className="space-y-3 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/60 p-3"
    >
      {/* 标题与配额摘要 */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-2">
          <ImagePlus
            className="size-4 shrink-0 text-[var(--primary)]"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span className="text-[13px] font-semibold text-[var(--foreground)]">
            参考图列表（必填，1–{DIAGNOSTIC_MAX_EDIT_IMAGES} 张，顺序有意义）
          </span>
        </div>
        <div className="flex flex-wrap items-center gap-1.5">
          <Badge
            variant={
              images.length > DIAGNOSTIC_MAX_EDIT_IMAGES
                ? 'abnormal'
                : images.length > 0
                  ? 'primary'
                  : 'neutral'
            }
            className="num-tabular"
          >
            {images.length} / {DIAGNOSTIC_MAX_EDIT_IMAGES} 张
          </Badge>
          <Badge
            variant={
              totalImageBytes > DIAGNOSTIC_MAX_TOTAL_IMAGE_BYTES
                ? 'abnormal'
                : 'neutral'
            }
            className="num-tabular"
          >
            文件 {formatFileBytes(totalImageBytes)} / 25 MiB
          </Badge>
          <Badge
            variant={
              estimatedMultipartBytes > DIAGNOSTIC_MAX_MULTIPART_BODY_BYTES
                ? 'abnormal'
                : 'neutral'
            }
            className="num-tabular"
          >
            估算体 {formatFileBytes(estimatedMultipartBytes)} / 36 MiB
          </Badge>
          {images.length > 0 && (
            <Button
              variant="ghost"
              size="sm"
              disabled={disabled}
              onClick={onClearImages}
              className="h-6 px-2 text-[11.5px]"
            >
              清空参考图
            </Button>
          )}
        </div>
      </div>

      {/* 可键盘聚焦的参考图投放区 */}
      <div
        role="button"
        tabIndex={disabled ? -1 : 0}
        aria-disabled={disabled}
        aria-label="选择或拖拽参考图（支持多选，按 Enter 或 Space 打开文件选择器）"
        onClick={openImagePicker}
        onKeyDown={handleImageKeyDown}
        onDragOver={(event) => {
          event.preventDefault()
          if (!disabled) setDraggingImages(true)
        }}
        onDragLeave={() => setDraggingImages(false)}
        onDrop={handleImageDrop}
        className={cn(
          'flex flex-col items-center justify-center gap-1.5 rounded-xl border border-dashed px-4 py-4 text-center transition-colors',
          disabled
            ? 'cursor-not-allowed border-[var(--border)] bg-[var(--elevated)]/40 opacity-60'
            : draggingImages
              ? 'cursor-pointer border-[var(--primary)] bg-[var(--primary-soft)]/70'
              : 'cursor-pointer border-[var(--border-strong)] bg-[var(--card)] hover:border-[var(--primary)] hover:bg-[var(--elevated)]/60',
        )}
      >
        <Upload
          className="size-4 text-[var(--muted-foreground)]"
          strokeWidth={1.75}
          aria-hidden="true"
        />
        <p className="text-[12.5px] font-medium text-[var(--foreground)]">
          点击、按 Enter/Space 或拖拽追加参考图（可多选，保序提交）
        </p>
        <p className="text-[11.5px] text-[var(--muted-foreground)]">
          支持 PNG / JPEG / GIF / WebP · 单文件 ≤
          {formatFileBytes(DIAGNOSTIC_MAX_SINGLE_IMAGE_BYTES)} · 单边 ≤8192 px ·
          单图 ≤3600 万像素
        </p>
      </div>

      <input
        ref={imageInputRef}
        type="file"
        multiple
        accept={ACCEPT_ATTR}
        disabled={disabled}
        aria-label="上传参考图文件输入"
        data-testid="diagnostic-images-input"
        className="sr-only"
        onChange={handleImageInputChange}
      />

      {/* 已选参考图有序列表 */}
      {images.length > 0 && (
        <ol
          aria-label="已选参考图顺序列表"
          className="space-y-2"
        >
          {images.map((item, idx) => {
            const itemErrors = imageErrorsByIndex.get(idx) ?? []
            const isPrimary = idx === 0
            return (
              <li
                key={item.localId}
                data-testid={`diagnostic-image-item-${idx}`}
                className={cn(
                  'rounded-lg border bg-[var(--card)] p-2.5 transition-colors',
                  itemErrors.length > 0
                    ? 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/25'
                    : isPrimary
                      ? 'border-[var(--primary-soft-border)]'
                      : 'border-[var(--border)]',
                )}
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex min-w-0 flex-1 items-center gap-2.5">
                    {item.previewUrl ? (
                      <img
                        src={item.previewUrl}
                        alt={`参考图 #${idx + 1} 预览`}
                        className="size-11 shrink-0 rounded-md border border-[var(--border)] bg-[var(--elevated)] object-cover"
                      />
                    ) : (
                      <div className="flex size-11 shrink-0 items-center justify-center rounded-md border border-[var(--border)] bg-[var(--elevated)] text-[11px] font-semibold text-[var(--muted-foreground)]">
                        #{idx + 1}
                      </div>
                    )}

                    <div className="min-w-0 flex-1 space-y-0.5">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <Badge variant={isPrimary ? 'primary' : 'neutral'}>
                          {isPrimary ? '#1 首图 · 蒙版基准' : `#${idx + 1}`}
                        </Badge>
                        <span className="truncate text-[12.5px] font-medium text-[var(--foreground)]">
                          {item.file.name}
                        </span>
                      </div>
                      <div className="flex flex-wrap items-center gap-2 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                        <span>{formatFileBytes(item.file.size)}</span>
                        <span>·</span>
                        <span>{item.file.type || '未知 MIME'}</span>
                        <span>·</span>
                        {item.probing ? (
                          <span className="inline-flex items-center gap-1">
                            <Loader2
                              className="size-3 animate-spin"
                              strokeWidth={1.75}
                              aria-hidden="true"
                            />
                            探测尺寸中…
                          </span>
                        ) : item.decodeError ? (
                          <span className="text-[var(--status-abnormal)]">
                            解码失败
                          </span>
                        ) : item.width && item.height ? (
                          <span>
                            {item.width} × {item.height} px
                          </span>
                        ) : (
                          <span>尺寸待校验</span>
                        )}
                      </div>
                    </div>
                  </div>

                  {/* 有序调整与删除控件 */}
                  <div className="flex shrink-0 items-center gap-1">
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      disabled={disabled || idx === 0}
                      aria-label={`置顶参考图 #${idx + 1}`}
                      title="置顶为首图 (#1)"
                      onClick={() => onMoveImage(idx, 0)}
                    >
                      <ArrowUpToLine
                        className="size-3.5"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                    </Button>
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      disabled={disabled || idx === 0}
                      aria-label={`上移参考图 #${idx + 1}`}
                      title="上移一位"
                      onClick={() => onMoveImage(idx, idx - 1)}
                    >
                      <ArrowUp
                        className="size-3.5"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                    </Button>
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      disabled={disabled || idx === images.length - 1}
                      aria-label={`下移参考图 #${idx + 1}`}
                      title="下移一位"
                      onClick={() => onMoveImage(idx, idx + 1)}
                    >
                      <ArrowDown
                        className="size-3.5"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                    </Button>
                    <Button
                      variant="danger-ghost"
                      size="icon-sm"
                      disabled={disabled}
                      aria-label={`移除参考图 #${idx + 1}`}
                      title="移除该参考图"
                      onClick={() => onRemoveImage(item.localId)}
                    >
                      <Trash2
                        className="size-3.5"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                    </Button>
                  </div>
                </div>

                {itemErrors.length > 0 && (
                  <ul
                    role="alert"
                    className="mt-2 space-y-1 border-t border-[var(--status-abnormal-border)]/50 pt-1.5 text-[11.5px] text-[var(--status-abnormal)]"
                  >
                    {itemErrors.map((err) => (
                      <li
                        key={`${err.code}-${err.message}`}
                        className="flex items-start gap-1.5"
                      >
                        <AlertCircle
                          className="mt-0.5 size-3.5 shrink-0"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                        <span>{err.message}</span>
                      </li>
                    ))}
                  </ul>
                )}
              </li>
            )
          })}
        </ol>
      )}

      {/* 聚合参考图校验错误（如总数 >16、合计 >25 MiB、估算体 >36 MiB 或缺少首图） */}
      {aggregateImageErrors.length > 0 && (
        <div
          role="alert"
          className="rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/45 px-3 py-2 text-[12px] text-[var(--status-abnormal)]"
        >
          <ul className="space-y-1">
            {aggregateImageErrors.map((err) => (
              <li
                key={`${err.code}-${err.message}`}
                className="flex items-start gap-1.5"
              >
                <AlertCircle
                  className="mt-0.5 size-3.5 shrink-0"
                  aria-hidden="true"
                />
                <span>{err.message}</span>
              </li>
            ))}
          </ul>
        </div>
      )}

      {/* 独立单张蒙版槽（可选，宽高须严格匹配首图 #1） */}
      <div className="space-y-2 border-t border-[var(--border)] pt-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex min-w-0 items-center gap-2">
            <Layers
              className="size-4 shrink-0 text-[var(--muted-foreground)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span className="text-[13px] font-semibold text-[var(--foreground)]">
              首图蒙版（可选，至多 1 张）
            </span>
          </div>
          {mask && (
            <div className="flex items-center gap-1.5">
              {maskMatchesPrimary && (
                <Badge variant="normal">
                  <CheckCircle2
                    className="size-3"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  与首图尺寸一致
                </Badge>
              )}
              <Button
                variant="outline"
                size="sm"
                disabled={disabled}
                onClick={openMaskPicker}
                className="h-7 px-2 text-[11.5px]"
              >
                替换蒙版
              </Button>
              <Button
                variant="danger-ghost"
                size="sm"
                disabled={disabled}
                onClick={() => onSetMask(null)}
                className="h-7 px-2 text-[11.5px]"
              >
                移除蒙版
              </Button>
            </div>
          )}
        </div>

        <p className="text-[11.5px] text-[var(--muted-foreground)]">
          蒙版宽高必须严格等于首张参考图（#1）尺寸；更换首图或调整列表顺序后会立即重新校验。
        </p>

        {mask ? (
          <div
            data-testid="diagnostic-mask-item"
            className={cn(
              'flex flex-wrap items-center gap-2.5 rounded-lg border bg-[var(--card)] p-2.5',
              maskErrors.length > 0
                ? 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/25'
                : 'border-[var(--border)]',
            )}
          >
            {mask.previewUrl ? (
              <img
                src={mask.previewUrl}
                alt="蒙版预览"
                className="size-11 shrink-0 rounded-md border border-[var(--border)] bg-[var(--elevated)] object-cover"
              />
            ) : (
              <div className="flex size-11 shrink-0 items-center justify-center rounded-md border border-[var(--border)] bg-[var(--elevated)] text-[11px] font-semibold text-[var(--muted-foreground)]">
                MASK
              </div>
            )}
            <div className="min-w-0 flex-1 space-y-0.5">
              <p className="truncate text-[12.5px] font-medium text-[var(--foreground)]">
                {mask.file.name}
              </p>
              <div className="flex flex-wrap items-center gap-2 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                <span>{formatFileBytes(mask.file.size)}</span>
                <span>·</span>
                <span>{mask.file.type || '未知 MIME'}</span>
                <span>·</span>
                {mask.probing ? (
                  <span className="inline-flex items-center gap-1">
                    <Loader2
                      className="size-3 animate-spin"
                      aria-hidden="true"
                    />
                    探测尺寸中…
                  </span>
                ) : mask.decodeError ? (
                  <span className="text-[var(--status-abnormal)]">
                    解码失败
                  </span>
                ) : mask.width && mask.height ? (
                  <span>
                    {mask.width} × {mask.height} px
                  </span>
                ) : (
                  <span>尺寸未知</span>
                )}
              </div>
            </div>
          </div>
        ) : (
          <div
            role="button"
            tabIndex={disabled ? -1 : 0}
            aria-disabled={disabled}
            aria-label="选择或拖拽首图蒙版文件（可选，按 Enter 或 Space 打开文件选择器）"
            onClick={openMaskPicker}
            onKeyDown={handleMaskKeyDown}
            onDragOver={(event) => {
              event.preventDefault()
              if (!disabled) setDraggingMask(true)
            }}
            onDragLeave={() => setDraggingMask(false)}
            onDrop={handleMaskDrop}
            className={cn(
              'flex items-center justify-between gap-3 rounded-lg border border-dashed px-3.5 py-2.5 text-[12px] transition-colors',
              disabled
                ? 'cursor-not-allowed border-[var(--border)] bg-[var(--elevated)]/40 opacity-60'
                : draggingMask
                  ? 'cursor-pointer border-[var(--primary)] bg-[var(--primary-soft)]/70'
                  : 'cursor-pointer border-[var(--border-strong)] bg-[var(--card)] hover:border-[var(--primary)] hover:bg-[var(--elevated)]/60',
            )}
          >
            <span className="text-[var(--muted-foreground)]">
              点击、按 Enter/Space 或拖拽上传可选蒙版（PNG/JPEG/GIF/WebP，须与首图等宽高）
            </span>
            <span className="shrink-0 font-medium text-[var(--primary-text)]">
              选择蒙版
            </span>
          </div>
        )}

        <input
          ref={maskInputRef}
          type="file"
          accept={ACCEPT_ATTR}
          disabled={disabled}
          aria-label="上传蒙版文件输入"
          data-testid="diagnostic-mask-input"
          className="sr-only"
          onChange={handleMaskInputChange}
        />

        {maskErrors.length > 0 && (
          <div
            role="alert"
            className="rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/45 px-3 py-2 text-[12px] text-[var(--status-abnormal)]"
          >
            <ul className="space-y-1">
              {maskErrors.map((err) => (
                <li
                  key={`${err.code}-${err.message}`}
                  className="flex items-start gap-1.5"
                >
                  <AlertCircle
                    className="mt-0.5 size-3.5 shrink-0"
                    aria-hidden="true"
                  />
                  <span>{err.message}</span>
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>
    </div>
  )
}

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
 * 单图测试多参考图有序投放区与首图蒙版独立槽（仅 ChatGPT 参考图编辑模式使用）：
 * - 拍平多层嵌套白卡，多图预览定高滚槽（max-h-[168px]）避免 16 张参考图把提交按钮推出首屏；
 * - 使用 dragDepth 计数消除拖拽经过子元素触发 dragleave 的高频闪烁；
 * - 支持键盘聚焦、Enter/Space 触发与有序上移/下移/置顶/移除，纯内存驻留不入全局缓存。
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
  const imageDragDepthRef = React.useRef(0)
  const maskDragDepthRef = React.useRef(0)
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
    if (disabled || event.nativeEvent.isComposing || event.keyCode === 229) {
      return
    }
    if (event.key === 'Enter' || event.key === ' ') {
      event.preventDefault()
      openImagePicker()
    }
  }

  const handleMaskKeyDown = (event: React.KeyboardEvent<HTMLDivElement>) => {
    if (disabled || event.nativeEvent.isComposing || event.keyCode === 229) {
      return
    }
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

  const handleImageDragEnter = (event: React.DragEvent<HTMLDivElement>) => {
    event.preventDefault()
    if (disabled) return
    imageDragDepthRef.current += 1
    setDraggingImages(true)
  }

  const handleImageDragOver = (event: React.DragEvent<HTMLDivElement>) => {
    event.preventDefault()
    if (!disabled && !draggingImages) {
      setDraggingImages(true)
    }
  }

  const handleImageDragLeave = (event: React.DragEvent<HTMLDivElement>) => {
    event.preventDefault()
    imageDragDepthRef.current = Math.max(0, imageDragDepthRef.current - 1)
    if (imageDragDepthRef.current === 0) {
      setDraggingImages(false)
    }
  }

  const handleImageDrop = (event: React.DragEvent<HTMLDivElement>) => {
    event.preventDefault()
    imageDragDepthRef.current = 0
    setDraggingImages(false)
    if (disabled) return
    const files = Array.from(event.dataTransfer.files ?? [])
    if (files.length > 0) {
      onAddImages(files)
    }
  }

  const handleMaskDragEnter = (event: React.DragEvent<HTMLDivElement>) => {
    event.preventDefault()
    if (disabled) return
    maskDragDepthRef.current += 1
    setDraggingMask(true)
  }

  const handleMaskDragOver = (event: React.DragEvent<HTMLDivElement>) => {
    event.preventDefault()
    if (!disabled && !draggingMask) {
      setDraggingMask(true)
    }
  }

  const handleMaskDragLeave = (event: React.DragEvent<HTMLDivElement>) => {
    event.preventDefault()
    maskDragDepthRef.current = Math.max(0, maskDragDepthRef.current - 1)
    if (maskDragDepthRef.current === 0) {
      setDraggingMask(false)
    }
  }

  const handleMaskDrop = (event: React.DragEvent<HTMLDivElement>) => {
    event.preventDefault()
    maskDragDepthRef.current = 0
    setDraggingMask(false)
    if (disabled) return
    const file = event.dataTransfer.files?.[0] ?? null
    if (file) {
      onSetMask(file)
    }
  }

  const countExceeded = images.length > DIAGNOSTIC_MAX_EDIT_IMAGES
  const totalBytesExceeded = totalImageBytes > DIAGNOSTIC_MAX_TOTAL_IMAGE_BYTES
  const multipartExceeded =
    estimatedMultipartBytes > DIAGNOSTIC_MAX_MULTIPART_BODY_BYTES

  return (
    <div
      aria-label="参考图与蒙版编辑文件区"
      className="space-y-2.5 border-y border-[var(--border)]/80 py-3"
    >
      {/* 标题与轻量配额摘要 */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-1.5">
          <ImagePlus
            className="size-3.5 shrink-0 text-[var(--primary)]"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span className="text-[12.5px] font-medium text-[var(--foreground)]">
            参考图（1–{DIAGNOSTIC_MAX_EDIT_IMAGES} 张，保序提交）
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-2 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
          <span
            className={cn(
              countExceeded && 'font-semibold text-[var(--status-abnormal)]',
            )}
          >
            {images.length}/{DIAGNOSTIC_MAX_EDIT_IMAGES} 张
          </span>
          <span aria-hidden="true">·</span>
          <span
            className={cn(
              (totalBytesExceeded || multipartExceeded) &&
                'font-semibold text-[var(--status-abnormal)]',
            )}
            title={`文件合计 ${formatFileBytes(totalImageBytes)} / 25 MiB · 请求体估算 ${formatFileBytes(estimatedMultipartBytes)} / 36 MiB`}
          >
            {formatFileBytes(totalImageBytes)} / 25 MiB
          </span>
          {images.length > 0 && (
            <Button
              variant="ghost"
              size="xs"
              disabled={disabled}
              onClick={onClearImages}
              className="h-6 px-1.5 text-[11.5px]"
            >
              清空
            </Button>
          )}
        </div>
      </div>

      {/* 扁平化参考图投放区（零多余嵌套白卡） */}
      <div
        role="button"
        tabIndex={disabled ? -1 : 0}
        aria-disabled={disabled}
        aria-label="选择或拖拽参考图（支持多选，按 Enter 或 Space 打开文件选择器）"
        onClick={openImagePicker}
        onKeyDown={handleImageKeyDown}
        onDragEnter={handleImageDragEnter}
        onDragOver={handleImageDragOver}
        onDragLeave={handleImageDragLeave}
        onDrop={handleImageDrop}
        className={cn(
          'flex flex-col items-center justify-center gap-1 rounded-lg border border-dashed px-3 py-3 text-center transition-colors outline-none',
          'focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]',
          disabled
            ? 'cursor-not-allowed border-[var(--border)] bg-[var(--canvas)]/35 opacity-60'
            : draggingImages
              ? 'cursor-pointer border-[var(--primary)] bg-[var(--primary-soft)]/60'
              : 'cursor-pointer border-[var(--border-strong)] bg-[var(--canvas)]/55 hover:border-[var(--primary)] hover:bg-[var(--canvas)]',
        )}
      >
        <div className="flex items-center gap-1.5 text-[12px] font-medium text-[var(--foreground)]">
          <Upload
            className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>点击或拖拽添加参考图（可多选）</span>
        </div>
        <p className="text-[11px] text-[var(--muted-foreground)]">
          PNG / JPEG / GIF / WebP · 单图 ≤
          {formatFileBytes(DIAGNOSTIC_MAX_SINGLE_IMAGE_BYTES)} · 单边 ≤8192 px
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

      {/* 定高滚槽：最多 16 张参考图也不撑爆表单高度 */}
      {images.length > 0 && (
        <ol
          aria-label="已选参考图顺序列表"
          className="console-scroll max-h-[168px] divide-y divide-[var(--border)]/70 overflow-y-auto rounded-lg border border-[var(--border)] bg-[var(--canvas)]/40"
        >
          {images.map((item, idx) => {
            const itemErrors = imageErrorsByIndex.get(idx) ?? []
            const isPrimary = idx === 0
            return (
              <li
                key={item.localId}
                data-testid={`diagnostic-image-item-${idx}`}
                className={cn(
                  'px-2.5 py-2 transition-colors',
                  itemErrors.length > 0 && 'bg-[var(--status-abnormal-bg)]/30',
                )}
              >
                <div className="flex items-center justify-between gap-2">
                  <div className="flex min-w-0 flex-1 items-center gap-2">
                    {item.previewUrl ? (
                      <img
                        src={item.previewUrl}
                        alt={`参考图 #${idx + 1} 预览`}
                        className="size-9 shrink-0 rounded-md border border-[var(--border)] bg-[var(--elevated)] object-cover"
                      />
                    ) : (
                      <div className="flex size-9 shrink-0 items-center justify-center rounded-md border border-[var(--border)] bg-[var(--elevated)] text-[11px] font-semibold text-[var(--muted-foreground)]">
                        #{idx + 1}
                      </div>
                    )}

                    <div className="min-w-0 flex-1 space-y-0.5">
                      <div className="flex items-center gap-1.5">
                        <Badge
                          variant={isPrimary ? 'primary' : 'neutral'}
                          className="shrink-0"
                        >
                          {isPrimary ? '#1 首图' : `#${idx + 1}`}
                        </Badge>
                        <span
                          className="truncate text-[12px] font-medium text-[var(--foreground)]"
                          title={item.file.name}
                        >
                          {item.file.name}
                        </span>
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5 text-[11px] text-[var(--muted-foreground)] num-tabular">
                        <span>{formatFileBytes(item.file.size)}</span>
                        <span aria-hidden="true">·</span>
                        {item.probing ? (
                          <span className="inline-flex items-center gap-1">
                            <Loader2
                              className="size-3 animate-spin"
                              strokeWidth={1.75}
                              aria-hidden="true"
                            />
                            解析尺寸…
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
                          <span>待校验</span>
                        )}
                      </div>
                    </div>
                  </div>

                  {/* 有序调整与移除控件 */}
                  <div className="flex shrink-0 items-center gap-0.5">
                    <Button
                      variant="ghost"
                      size="icon-xs"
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
                      size="icon-xs"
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
                      size="icon-xs"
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
                      size="icon-xs"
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
                    className="mt-1.5 space-y-0.5 text-[11px] text-[var(--status-abnormal)]"
                  >
                    {itemErrors.map((err) => (
                      <li
                        key={`${err.code}-${err.message}`}
                        className="flex items-start gap-1"
                      >
                        <AlertCircle
                          className="mt-0.5 size-3 shrink-0"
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

      {/* 聚合参考图校验错误 */}
      {aggregateImageErrors.length > 0 && (
        <ul
          role="alert"
          className="space-y-1 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/40 px-2.5 py-2 text-[11.5px] text-[var(--status-abnormal)]"
        >
          {aggregateImageErrors.map((err) => (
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

      {/* 独立单张蒙版槽（可选，宽高须严格匹配首图 #1） */}
      <div className="space-y-2 border-t border-[var(--border)]/70 pt-2.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex min-w-0 items-center gap-1.5">
            <Layers
              className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span className="text-[12.5px] font-medium text-[var(--foreground)]">
              首图蒙版（可选，须与首图等宽高）
            </span>
          </div>
          {mask && (
            <div className="flex items-center gap-1">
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
                variant="ghost"
                size="xs"
                disabled={disabled}
                onClick={openMaskPicker}
              >
                替换
              </Button>
              <Button
                variant="danger-ghost"
                size="xs"
                disabled={disabled}
                onClick={() => onSetMask(null)}
              >
                移除
              </Button>
            </div>
          )}
        </div>

        {mask ? (
          <div
            data-testid="diagnostic-mask-item"
            className={cn(
              'flex items-center gap-2 rounded-lg border px-2.5 py-2',
              maskErrors.length > 0
                ? 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/25'
                : 'border-[var(--border)] bg-[var(--canvas)]/45',
            )}
          >
            {mask.previewUrl ? (
              <img
                src={mask.previewUrl}
                alt="蒙版预览"
                className="size-9 shrink-0 rounded-md border border-[var(--border)] bg-[var(--elevated)] object-cover"
              />
            ) : (
              <div className="flex size-9 shrink-0 items-center justify-center rounded-md border border-[var(--border)] bg-[var(--elevated)] text-[10px] font-semibold text-[var(--muted-foreground)]">
                MASK
              </div>
            )}
            <div className="min-w-0 flex-1 space-y-0.5">
              <p
                className="truncate text-[12px] font-medium text-[var(--foreground)]"
                title={mask.file.name}
              >
                {mask.file.name}
              </p>
              <div className="flex flex-wrap items-center gap-1.5 text-[11px] text-[var(--muted-foreground)] num-tabular">
                <span>{formatFileBytes(mask.file.size)}</span>
                <span aria-hidden="true">·</span>
                {mask.probing ? (
                  <span className="inline-flex items-center gap-1">
                    <Loader2
                      className="size-3 animate-spin"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    解析尺寸…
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
            onDragEnter={handleMaskDragEnter}
            onDragOver={handleMaskDragOver}
            onDragLeave={handleMaskDragLeave}
            onDrop={handleMaskDrop}
            className={cn(
              'flex items-center justify-between gap-2 rounded-lg border border-dashed px-3 py-2 text-[11.5px] transition-colors outline-none',
              'focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]',
              disabled
                ? 'cursor-not-allowed border-[var(--border)] bg-[var(--canvas)]/35 opacity-60'
                : draggingMask
                  ? 'cursor-pointer border-[var(--primary)] bg-[var(--primary-soft)]/60'
                  : 'cursor-pointer border-[var(--border-strong)] bg-[var(--canvas)]/55 hover:border-[var(--primary)] hover:bg-[var(--canvas)]',
            )}
          >
            <span className="truncate text-[var(--muted-foreground)]">
              点击或拖拽上传蒙版（PNG/JPEG/GIF/WebP）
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
          <ul
            role="alert"
            className="space-y-1 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/40 px-2.5 py-2 text-[11.5px] text-[var(--status-abnormal)]"
          >
            {maskErrors.map((err) => (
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
      </div>
    </div>
  )
}

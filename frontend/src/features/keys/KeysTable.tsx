import { useRef, useState } from 'react'
import {
  AlertTriangle,
  CheckCircle2,
  CircleDashed,
  Eye,
  KeyRound,
  MoreHorizontal,
  Pencil,
  Power,
  Shield,
  Trash2,
} from 'lucide-react'
import type { ApiKeyRecord } from '@/contracts/console'
import { formatUtc8DateTime } from '@/lib/formatters'
import { cn } from '@/lib/utils'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import {
  formatIpSummary,
  formatRouteModeLabel,
  isChatgptAllowedByRecord,
  normalizeRouteMode,
  resolveChannelDisplayName,
  resolveChannelMode,
} from './keysHelpers'

export interface KeysTableProps {
  items: readonly ApiKeyRecord[]
  channelLabelMap: ReadonlyMap<string, string>
  canManage: boolean
  writeLocked: boolean
  isMidNarrow: boolean
  isInitialLoading: boolean
  showSkeleton: boolean
  /** 宽表列显隐映射（默认全显）；锁定列 name / status / actions 始终可见 */
  columnVisibility?: Readonly<Record<string, boolean>>
  onOpenEdit: (item: ApiKeyRecord) => void
  onRequestToggle: (item: ApiKeyRecord) => void
  onRequestRotate: (item: ApiKeyRecord) => void
  onRequestDelete: (item: ApiKeyRecord) => void
}

function KeyStatusBadge({ enabled }: { enabled: boolean }) {
  if (enabled) {
    return (
      <Badge variant="normal">
        <CheckCircle2 className="h-[13px] w-[13px] shrink-0" aria-hidden="true" />
        <span>已启用</span>
      </Badge>
    )
  }
  return (
    <Badge variant="disabled">
      <CircleDashed className="h-[13px] w-[13px] shrink-0" aria-hidden="true" />
      <span>已禁用</span>
    </Badge>
  )
}

function KeyAuthBadges({
  item,
  channelLabelMap,
}: {
  item: ApiKeyRecord
  channelLabelMap: ReadonlyMap<string, string>
}) {
  const mode = resolveChannelMode(item.allowedChannels)
  const showRoute = isChatgptAllowedByRecord(item)
  const routeMode = normalizeRouteMode(item.allowedRoutes)

  return (
    <div className="flex flex-wrap items-center gap-1">
      {mode === 'all' && <Badge variant="primary">全部渠道</Badge>}
      {mode === 'legacy_none' && (
        <Badge
          variant="abnormal"
          title="历史零授权：原授权渠道已全部下线，当前不可调用任何渠道"
        >
          <AlertTriangle className="h-3 w-3 shrink-0" aria-hidden="true" />
          <span>历史零授权</span>
        </Badge>
      )}
      {mode === 'selected' &&
        (item.allowedChannels ?? []).map((ch) => (
          <Badge key={ch} variant="info">
            {resolveChannelDisplayName(ch, channelLabelMap)}
          </Badge>
        ))}

      {showRoute && (
        <Badge
          variant={routeMode === 'auto' ? 'neutral' : 'limited'}
          title={`ChatGPT 执行线路：${formatRouteModeLabel(routeMode)}`}
        >
          {formatRouteModeLabel(routeMode)}
        </Badge>
      )}
    </div>
  )
}

function buildIpTitle(item: ApiKeyRecord): string {
  const parts: string[] = []
  if (item.ipAllow.length > 0) {
    parts.push(`允许名单：${item.ipAllow.join(', ')}`)
  }
  if (item.ipDeny.length > 0) {
    parts.push(`拒绝名单：${item.ipDeny.join(', ')}`)
  }
  return parts.length > 0 ? parts.join('；') : '未配置单密钥 IP 限制'
}

function KeyRowMoreMenu({
  item,
  disabled,
  onRequestRotate,
  onRequestDelete,
}: {
  item: ApiKeyRecord
  disabled: boolean
  onRequestRotate: (item: ApiKeyRecord) => void
  onRequestDelete: (item: ApiKeyRecord) => void
}) {
  const [open, setOpen] = useState(false)
  const triggerRef = useRef<HTMLButtonElement | null>(null)
  const openingModalRef = useRef(false)

  const handleOpenConfirmAction = (action: (record: ApiKeyRecord) => void) => {
    openingModalRef.current = true
    // 先将焦点显式移回常驻触发按钮，避免 Popover 卸载造成菜单项成为 detached 节点，
    // 确保随后挂载的 ConfirmActionDialog 捕获存活的 triggerRef.current 作为回焦目标。
    triggerRef.current?.focus({ preventScroll: true })
    setOpen(false)
    action(item)
  }

  return (
    <Popover
      open={open}
      onOpenChange={(nextOpen) => {
        if (nextOpen) {
          openingModalRef.current = false
        }
        setOpen(nextOpen)
      }}
    >
      <PopoverTrigger asChild>
        <Button
          ref={triggerRef}
          variant="ghost"
          size="icon-sm"
          disabled={disabled}
          data-key-more-trigger={item.id}
          title="更多操作"
          aria-label={`更多操作 ${item.name}`}
          className="size-7 hover:text-[var(--foreground)]"
        >
          <MoreHorizontal className="size-3.5" aria-hidden="true" />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="end"
        sideOffset={4}
        className="w-40 p-1"
        aria-label={`密钥 ${item.name} 更多操作`}
        onCloseAutoFocus={(event) => {
          if (openingModalRef.current) {
            event.preventDefault()
            openingModalRef.current = false
          }
        }}
      >
        <button
          type="button"
          disabled={disabled}
          onClick={() => handleOpenConfirmAction(onRequestRotate)}
          className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:cursor-not-allowed disabled:opacity-50"
        >
          <KeyRound
            className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
            aria-hidden="true"
          />
          <span>轮换密钥</span>
        </button>

        <div className="my-1 border-t border-[var(--border)]" />

        <button
          type="button"
          disabled={disabled}
          onClick={() => handleOpenConfirmAction(onRequestDelete)}
          className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--status-abnormal)] transition-colors hover:bg-[var(--status-abnormal-bg)] disabled:cursor-not-allowed disabled:opacity-50"
        >
          <Trash2 className="size-3.5 shrink-0" aria-hidden="true" />
          <span>删除密钥</span>
        </button>
      </PopoverContent>
    </Popover>
  )
}

export function KeysTable({
  items,
  channelLabelMap,
  canManage,
  writeLocked,
  isMidNarrow,
  isInitialLoading,
  showSkeleton,
  columnVisibility,
  onOpenEdit,
  onRequestToggle,
  onRequestRotate,
  onRequestDelete,
}: KeysTableProps) {
  const showAuth = columnVisibility?.auth !== false
  const showIp = columnVisibility?.ip !== false
  const showUsage = columnVisibility?.usage !== false
  const showActivity = !isMidNarrow && columnVisibility?.activity !== false
  const colCount =
    3 +
    (showAuth ? 1 : 0) +
    (showIp ? 1 : 0) +
    (showUsage ? 1 : 0) +
    (showActivity ? 1 : 0)

  return (
    <table className="w-full shrink-0 border-separate border-spacing-0 text-left">
      <thead>
        <tr>
          <th
            scope="col"
            className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-3 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
          >
            密钥名称 / 前缀
          </th>
          <th
            scope="col"
            className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
          >
            状态
          </th>
          {showAuth && (
            <th
              scope="col"
              className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
            >
              渠道 / 线路授权
            </th>
          )}
          {showIp && (
            <th
              scope="col"
              className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
            >
              单钥 IP 限制
            </th>
          )}
          {showUsage && (
            <th
              scope="col"
              title="按密钥历史累计调用次数（非图片张数，也非当页合计）"
              className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
            >
              累计调用统计
            </th>
          )}
          {showActivity && (
            <th
              scope="col"
              className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
            >
              最近使用 / 轮换
            </th>
          )}
          <th
            scope="col"
            className="sticky top-0 right-0 z-20 h-9 w-[108px] border-b border-l border-[var(--border)] bg-[var(--elevated)] px-2 text-center text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)] [border-left-style:dashed]"
          >
            操作
          </th>
        </tr>
      </thead>

      <tbody>
        {isInitialLoading
          ? showSkeleton &&
            Array.from({ length: 5 }, (_, idx) => (
              <tr key={`key-skel-${idx}`} aria-hidden="true">
                {Array.from({ length: colCount }, (__, colIdx) => (
                  <td
                    key={`col-${colIdx}`}
                    className="h-14 border-b border-[var(--border)] px-3"
                  >
                    <div
                      className={cn(
                        'console-skeleton h-4 rounded',
                        colIdx === colCount - 1 ? 'mx-auto w-20' : 'w-3/4',
                      )}
                    />
                  </td>
                ))}
              </tr>
            ))
          : items.map((item) => {
              const hasIpRules =
                item.ipAllow.length > 0 || item.ipDeny.length > 0
              const ipSummary = formatIpSummary(item.ipAllow, item.ipDeny)
              const ipTitle = buildIpTitle(item)
              const lastUsedDisplay = formatUtc8DateTime(item.lastUsedAt)
              const rotatedDisplay = formatUtc8DateTime(item.rotatedAt)

              return (
                <tr
                  key={item.id}
                  data-key-row={item.id}
                  className="group/row transition-colors hover:bg-[var(--hover)] [&:not(:last-child)>td]:border-b"
                >
                  <td className="border-[var(--border)] px-3 py-2.5 align-middle">
                    <div className="min-w-[160px] max-w-[260px] space-y-0.5">
                      <div
                        className="truncate text-[13px] font-medium text-[var(--foreground)]"
                        title={item.name}
                      >
                        {item.name}
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5 text-[11.5px] text-[var(--muted-foreground)]">
                        <code
                          className="font-mono-tech rounded bg-[var(--elevated)] px-1.5 py-0.5 text-[11px] text-[var(--foreground)]"
                          title={`密钥前缀：${item.keyPrefix}`}
                        >
                          {item.keyPrefix}
                        </code>
                        <span
                          className="font-mono-tech max-w-[132px] truncate text-[11px] text-[var(--subtle-foreground)]"
                          title={`稳定 ID：${item.id}`}
                        >
                          {item.id}
                        </span>
                      </div>
                    </div>
                  </td>

                  <td className="border-[var(--border)] px-2.5 py-2.5 align-middle">
                    <KeyStatusBadge enabled={item.enabled} />
                  </td>

                  {showAuth && (
                    <td className="max-w-[240px] border-[var(--border)] px-2.5 py-2.5 align-middle">
                      <KeyAuthBadges
                        item={item}
                        channelLabelMap={channelLabelMap}
                      />
                    </td>
                  )}

                  {showIp && (
                    <td className="border-[var(--border)] px-2.5 py-2.5 align-middle whitespace-nowrap">
                      <span
                        title={ipTitle}
                        className={cn(
                          'inline-flex items-center gap-1 text-[12px] num-tabular',
                          hasIpRules
                            ? 'font-medium text-[var(--foreground)]'
                            : 'text-[var(--muted-foreground)]',
                        )}
                      >
                        {hasIpRules && (
                          <Shield
                            className="size-3.5 shrink-0 text-[var(--primary-text)]"
                            aria-hidden="true"
                          />
                        )}
                        <span>{ipSummary}</span>
                      </span>
                    </td>
                  )}

                  {showUsage && (
                    <td className="border-[var(--border)] px-2.5 py-2.5 align-middle whitespace-nowrap">
                      <div
                        className="space-y-0.5 num-tabular"
                        title="累计调用统计（按密钥历史累计调用次数，非图片张数或当页合计）"
                      >
                        <div className="text-[13px] font-semibold text-[var(--foreground)]">
                          {item.usageSummary.totalCalls} 次
                        </div>
                        <div className="text-[11px] text-[var(--muted-foreground)]">
                          成功 {item.usageSummary.successCalls} · 失败{' '}
                          {item.usageSummary.failedCalls}
                        </div>
                      </div>
                    </td>
                  )}

                  {showActivity && (
                    <td className="border-[var(--border)] px-2.5 py-2.5 align-middle whitespace-nowrap">
                      <div className="space-y-0.5 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                        <div>使用：{lastUsedDisplay}</div>
                        <div>轮换：{rotatedDisplay}</div>
                      </div>
                    </td>
                  )}

                  <td className="sticky right-0 z-[2] border-l border-[var(--border)] bg-[var(--card)] px-2 py-2 align-middle text-center transition-colors [border-left-style:dashed] group-hover/row:bg-[var(--elevated)]">
                    {/* DawmUI 操作列上限：2 高频直露图标（编辑 + 启停）+ 1 更多菜单（轮换 / 删除） */}
                    <div className="inline-flex items-center justify-center gap-0.5">
                      <Tooltip>
                        <TooltipTrigger asChild>
                          <Button
                            variant="ghost"
                            size="icon-sm"
                            data-key-trigger={item.id}
                            aria-label={
                              canManage
                                ? `编辑密钥 ${item.name}`
                                : `查看密钥 ${item.name}`
                            }
                            onClick={() => onOpenEdit(item)}
                            className="size-7 hover:text-[var(--primary-text)]"
                          >
                            {canManage ? (
                              <Pencil className="size-3.5" aria-hidden="true" />
                            ) : (
                              <Eye className="size-3.5" aria-hidden="true" />
                            )}
                          </Button>
                        </TooltipTrigger>
                        <TooltipContent side="bottom">
                          {canManage ? '查看与编辑' : '查看详情'}
                        </TooltipContent>
                      </Tooltip>

                      <Tooltip>
                        <TooltipTrigger asChild>
                          <Button
                            variant="ghost"
                            size="icon-sm"
                            disabled={!canManage || writeLocked}
                            aria-label={
                              item.enabled
                                ? `禁用密钥 ${item.name}`
                                : `启用密钥 ${item.name}`
                            }
                            onClick={() => onRequestToggle(item)}
                            className={cn(
                              'size-7',
                              item.enabled
                                ? 'hover:text-[var(--status-limited)]'
                                : 'hover:text-[var(--status-normal)]',
                            )}
                          >
                            <Power className="size-3.5" aria-hidden="true" />
                          </Button>
                        </TooltipTrigger>
                        <TooltipContent side="bottom">
                          {item.enabled ? '禁用密钥' : '启用密钥'}
                        </TooltipContent>
                      </Tooltip>

                      <KeyRowMoreMenu
                        item={item}
                        disabled={!canManage || writeLocked}
                        onRequestRotate={onRequestRotate}
                        onRequestDelete={onRequestDelete}
                      />
                    </div>
                  </td>
                </tr>
              )
            })}
      </tbody>
    </table>
  )
}

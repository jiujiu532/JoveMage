import {
  AlertTriangle,
  CheckCircle2,
  CircleDashed,
  Eye,
  FileText,
  History,
  KeyRound,
  Pencil,
  Power,
  Shield,
  Trash2,
} from 'lucide-react'
import type { ApiKeyRecord } from '@/contracts/console'
import { formatUtc8DateTime } from '@/lib/formatters'
import { MicroCopyButton } from '@/components/console/CollapsibleErrorBar'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  formatIpSummary,
  formatRouteModeLabel,
  isChatgptAllowedByRecord,
  normalizeRouteMode,
  resolveChannelDisplayName,
  resolveChannelMode,
} from './keysHelpers'

export interface KeysCardsProps {
  items: readonly ApiKeyRecord[]
  channelLabelMap: ReadonlyMap<string, string>
  canManage: boolean
  writeLocked: boolean
  isInitialLoading: boolean
  showSkeleton: boolean
  onOpenEdit: (item: ApiKeyRecord) => void
  onRequestToggle: (item: ApiKeyRecord) => void
  onRequestRotate: (item: ApiKeyRecord) => void
  onRequestDelete: (item: ApiKeyRecord) => void
  onViewHistory?: (item: ApiKeyRecord) => void
  onViewCalls?: (item: ApiKeyRecord) => void
}

export function KeysCards({
  items,
  channelLabelMap,
  canManage,
  writeLocked,
  isInitialLoading,
  showSkeleton,
  onOpenEdit,
  onRequestToggle,
  onRequestRotate,
  onRequestDelete,
  onViewHistory,
  onViewCalls,
}: KeysCardsProps) {
  if (isInitialLoading) {
    if (!showSkeleton) {
      return <div className="min-h-[200px]" aria-busy="true" />
    }
    return (
      <div className="grid grid-cols-1 gap-3" aria-hidden="true">
        {Array.from({ length: 3 }, (_, idx) => (
          <div
            key={`key-card-skel-${idx}`}
            className="space-y-3 rounded-xl border border-[var(--border)] bg-[var(--card)] p-4 shadow-[var(--shadow-sm)]"
          >
            <div className="flex items-start justify-between gap-2">
              <div className="console-skeleton h-4 w-36 rounded" />
              <div className="console-skeleton h-5 w-16 rounded" />
            </div>
            <div className="grid grid-cols-2 gap-2">
              <div className="console-skeleton h-4 w-28 rounded" />
              <div className="console-skeleton h-4 w-24 rounded" />
            </div>
            <div className="console-skeleton h-8 w-full rounded" />
          </div>
        ))}
      </div>
    )
  }

  return (
    <div className="grid grid-cols-1 gap-3">
      {items.map((item) => {
        const mode = resolveChannelMode(item.allowedChannels)
        const showRoute = isChatgptAllowedByRecord(item)
        const routeMode = normalizeRouteMode(item.allowedRoutes)
        const hasIpRules = item.ipAllow.length > 0 || item.ipDeny.length > 0

        const channelText =
          mode === 'all'
            ? '全部渠道'
            : (item.allowedChannels ?? [])
                .map((ch) => resolveChannelDisplayName(ch, channelLabelMap))
                .join(' · ')

        return (
          <article
            key={item.id}
            data-key-card={item.id}
            className="dk-mob-dl-card gap-3 p-3.5 shadow-[var(--shadow-sm)]"
          >
            <div className="flex items-start justify-between gap-2">
              <div className="min-w-0 flex-1 space-y-1">
                <h3 className="wrap-anywhere text-[14px] leading-snug font-semibold text-[var(--foreground)]">
                  {item.name}
                </h3>
                <div className="dk-copyable flex-wrap text-[11px] text-[var(--muted-foreground)]">
                  <code className="font-mono-tech rounded bg-[var(--elevated)] px-1.5 py-0.5 text-[11px] text-[var(--foreground)]">
                    {item.keyPrefix}
                  </code>
                  <span className="font-mono-tech break-all text-[var(--subtle-foreground)]">
                    {item.id}
                  </span>
                  <MicroCopyButton
                    value={item.id}
                    label={`复制密钥 ID ${item.id}`}
                    copiedText="已复制密钥 ID"
                  />
                </div>
              </div>
              {item.enabled ? (
                <Badge variant="normal" className="shrink-0">
                  <CheckCircle2 className="h-3 w-3" strokeWidth={1.75} aria-hidden="true" />
                  <span>已启用</span>
                </Badge>
              ) : (
                <Badge variant="disabled" className="shrink-0">
                  <CircleDashed className="h-3 w-3" strokeWidth={1.75} aria-hidden="true" />
                  <span>已禁用</span>
                </Badge>
              )}
            </div>

            <div className="flex flex-wrap items-center gap-1.5 text-[12px]">
              {mode === 'legacy_none' ? (
                <Badge variant="abnormal">
                  <AlertTriangle className="h-3 w-3" strokeWidth={1.75} aria-hidden="true" />
                  <span>历史零授权</span>
                </Badge>
              ) : (
                <>
                  <span className="font-medium text-[var(--foreground)]">
                    {channelText}
                  </span>
                  {showRoute &&
                    (routeMode === 'auto' ? (
                      <span className="text-[11.5px] text-[var(--muted-foreground)]">
                        · 自动分流
                      </span>
                    ) : (
                      <span className="inline-flex h-[20px] items-center rounded bg-[var(--elevated)] px-1.5 text-[11px] font-medium text-[var(--muted-foreground)]">
                        {formatRouteModeLabel(routeMode)}
                      </span>
                    ))}
                </>
              )}
            </div>

            <dl className="grid grid-cols-2 gap-x-3 gap-y-2 text-[12px]">
              <div className="min-w-0">
                <dt className="text-[11px] text-[var(--muted-foreground)]">
                  累计调用统计
                </dt>
                <dd className="mt-0.5 num-tabular">
                  <span className="font-semibold text-[var(--foreground)]">
                    {item.usageSummary.totalCalls} 次
                  </span>
                  <span className="ml-1 text-[11px] text-[var(--muted-foreground)]">
                    （成 {item.usageSummary.successCalls} / 败{' '}
                    {item.usageSummary.failedCalls}）
                  </span>
                </dd>
              </div>

              <div className="min-w-0">
                <dt className="text-[11px] text-[var(--muted-foreground)]">
                  单钥 IP 限制
                </dt>
                <dd className="mt-0.5 flex items-center gap-1 text-[var(--foreground)] num-tabular">
                  {hasIpRules && (
                    <Shield
                      className="size-3 shrink-0 text-[var(--primary-text)]"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  )}
                  <span className="truncate">
                    {formatIpSummary(item.ipAllow, item.ipDeny)}
                  </span>
                </dd>
              </div>

              <div className="min-w-0">
                <dt className="text-[11px] text-[var(--muted-foreground)]">
                  最近使用
                </dt>
                <dd className="mt-0.5 text-[var(--muted-foreground)] num-tabular">
                  {formatUtc8DateTime(item.lastUsedAt)}
                </dd>
              </div>

              <div className="min-w-0">
                <dt className="text-[11px] text-[var(--muted-foreground)]">
                  最近轮换
                </dt>
                <dd className="mt-0.5 text-[var(--muted-foreground)] num-tabular">
                  {formatUtc8DateTime(item.rotatedAt)}
                </dd>
              </div>
            </dl>

            <div className="flex flex-wrap items-center gap-1.5 border-t border-[var(--border)] pt-2.5">
              <Button
                variant="outline"
                size="sm"
                data-key-trigger={item.id}
                aria-label={
                  canManage
                    ? `编辑密钥 ${item.name}`
                    : `查看密钥 ${item.name}`
                }
                onClick={() => onOpenEdit(item)}
                className="h-7 px-2.5 text-[12px]"
              >
                {canManage ? (
                  <Pencil className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                ) : (
                  <Eye className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                )}
                <span>{canManage ? '编辑' : '查看'}</span>
              </Button>

              <Button
                variant="outline"
                size="sm"
                disabled={!canManage || writeLocked}
                aria-label={
                  item.enabled
                    ? `禁用密钥 ${item.name}`
                    : `启用密钥 ${item.name}`
                }
                onClick={() => onRequestToggle(item)}
                className="h-7 px-2.5 text-[12px]"
              >
                <Power className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                <span>{item.enabled ? '禁用' : '启用'}</span>
              </Button>

              <Button
                variant="outline"
                size="sm"
                disabled={!canManage || writeLocked}
                aria-label={`轮换密钥 ${item.name}`}
                onClick={() => onRequestRotate(item)}
                className="h-7 px-2.5 text-[12px]"
              >
                <KeyRound className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                <span>轮换</span>
              </Button>

              {onViewCalls && (
                <Button
                  variant="outline"
                  size="sm"
                  data-return-focus-id={`key-calls-trigger:${item.id}`}
                  aria-label={`查看密钥请求 ${item.name}`}
                  onClick={() => onViewCalls(item)}
                  className="h-7 px-2.5 text-[12px]"
                >
                  <FileText
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>查看请求</span>
                </Button>
              )}

              {onViewHistory && (
                <Button
                  variant="outline"
                  size="sm"
                  data-return-focus-id={`key-history-trigger:${item.id}`}
                  aria-label={`查看密钥修改历史 ${item.name}`}
                  onClick={() => onViewHistory(item)}
                  className="h-7 px-2.5 text-[12px]"
                >
                  <History className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                  <span>修改历史</span>
                </Button>
              )}

              <Button
                variant="danger-ghost"
                size="sm"
                disabled={!canManage || writeLocked}
                aria-label={`删除密钥 ${item.name}`}
                onClick={() => onRequestDelete(item)}
                className="ml-auto h-7 px-2.5 text-[12px]"
              >
                <Trash2 className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                <span>删除</span>
              </Button>
            </div>
          </article>
        )
      })}
    </div>
  )
}

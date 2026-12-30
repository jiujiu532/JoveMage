import { Activity, AlertTriangle, Eye } from 'lucide-react'
import type {
  ProxyAggregateSnapshot,
  ProxyRuntimeSnapshot,
} from '@/contracts/console'
import { Badge } from '@/components/ui/badge'
import { formatConcurrencyLabel, maskProxyUrlForDisplay } from './proxyHelpers'

export interface ProxyRuntimeStripProps {
  runtime: ProxyRuntimeSnapshot | undefined
  aggregate: ProxyAggregateSnapshot | undefined
  runtimeError: boolean
  aggregateError: boolean
  loading: boolean
}

function formatProxySourceLabel(source: string): string {
  switch (source.trim().toLowerCase()) {
    case 'default':
      return '默认出口'
    case 'runtime':
      return '独立运行态'
    case 'basic':
      return '历史基础配置'
    case 'direct':
      return '直连'
    default:
      return source.trim() || '—'
  }
}

export function ProxyRuntimeStrip({
  runtime,
  aggregate,
  runtimeError,
  aggregateError,
  loading,
}: ProxyRuntimeStripProps) {
  const status = runtime?.status
  const runtimeCfg = runtime?.runtime

  const effectiveEgress =
    status?.egressLabel ||
    (status?.egressKey ? maskProxyUrlForDisplay(status.egressKey) : '') ||
    (aggregate?.defaultRef ? maskProxyUrlForDisplay(aggregate.defaultRef) : '') ||
    '未配置显式代理'

  const accountGroupBindings = aggregate
    ? aggregate.accountGroups.filter(
        (ag) => ag.proxyGroupId.length > 0 || ag.hasProxy,
      ).length
    : null

  return (
    <div
      aria-label="代理运行态只读状态条"
      className="rounded-lg border border-[var(--border)] bg-[var(--canvas)]/70 px-3.5 py-2.5 text-[12px]"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <span className="inline-flex items-center gap-1.5 font-medium text-[var(--foreground)]">
            <Activity
              className="size-3.5 shrink-0 text-[var(--primary)]"
              aria-hidden="true"
            />
            <span>当前运行态与聚合快照</span>
          </span>
          <Badge variant="neutral" className="h-5 px-1.5 text-[11px]">
            <Eye className="size-3" aria-hidden="true" />
            <span>只读（非编辑基线）</span>
          </Badge>
        </div>

        {(runtimeError || aggregateError) && (
          <span
            role="status"
            className="inline-flex items-center gap-1 text-[11.5px] text-[var(--status-limited)]"
          >
            <AlertTriangle className="size-3.5 shrink-0" aria-hidden="true" />
            <span>
              {runtimeError && aggregateError
                ? '运行态与聚合只读快照暂不可用'
                : runtimeError
                  ? '运行态快照读取失败'
                  : '聚合状态读取失败'}
            </span>
          </span>
        )}
      </div>

      {loading && !status && !aggregate ? (
        <div
          className="mt-2 grid grid-cols-1 gap-2 sm:grid-cols-3"
          aria-busy="true"
        >
          <div className="console-skeleton h-5 rounded" />
          <div className="console-skeleton h-5 rounded" />
          <div className="console-skeleton h-5 rounded" />
        </div>
      ) : (
        <dl className="mt-2 grid grid-cols-1 gap-x-4 gap-y-1.5 border-t border-[var(--border)] pt-2 sm:grid-cols-2 lg:grid-cols-4">
          <div className="min-w-0">
            <dt className="text-[11px] text-[var(--muted-foreground)]">
              运行态出口
            </dt>
            <dd
              className="truncate font-medium text-[var(--foreground)]"
              title={effectiveEgress}
            >
              {effectiveEgress}
            </dd>
          </div>

          <div className="min-w-0">
            <dt className="text-[11px] text-[var(--muted-foreground)]">
              来源与模式
            </dt>
            <dd className="truncate text-[var(--foreground)]">
              {status
                ? `${formatProxySourceLabel(status.proxySource)} · ${
                    runtimeCfg?.enabled
                      ? runtimeCfg.egressMode === 'single_proxy'
                        ? '单代理覆盖'
                        : '直连模式'
                      : '独立覆盖未启用'
                  }`
                : '—'}
            </dd>
          </div>

          <div className="min-w-0">
            <dt className="text-[11px] text-[var(--muted-foreground)]">
              运行态参考并发
            </dt>
            <dd className="truncate text-[var(--foreground)] num-tabular">
              {status
                ? formatConcurrencyLabel(status.imageConcurrencyLimit)
                : '—'}
            </dd>
          </div>

          <div className="min-w-0">
            <dt className="text-[11px] text-[var(--muted-foreground)]">
              聚合视图关联
            </dt>
            <dd className="truncate text-[var(--foreground)] num-tabular">
              {aggregate
                ? `${aggregate.groups.length} 组 · ${aggregate.namedProfiles.length} 命名配置 · ${accountGroupBindings ?? 0} 账号组绑定`
                : '—'}
            </dd>
          </div>
        </dl>
      )}
    </div>
  )
}

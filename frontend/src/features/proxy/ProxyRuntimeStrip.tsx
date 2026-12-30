import { AlertTriangle } from 'lucide-react'
import type {
  ProxyAggregateSnapshot,
  ProxyRuntimeSnapshot,
} from '@/contracts/console'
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
      className="border-b border-[var(--border)] bg-[var(--canvas)]/45 px-5 py-3 text-[12px]"
    >
      {(runtimeError || aggregateError) && (
        <div
          role="status"
          className="mb-2 inline-flex items-center gap-1.5 text-[11.5px] text-[var(--status-limited)]"
        >
          <AlertTriangle className="size-3.5 shrink-0" aria-hidden="true" />
          <span>
            {runtimeError && aggregateError
              ? '运行态与聚合只读快照暂不可用'
              : runtimeError
                ? '运行态快照读取失败'
                : '聚合状态读取失败'}
          </span>
        </div>
      )}

      {loading && !status && !aggregate ? (
        <div
          className="grid grid-cols-1 gap-x-5 gap-y-2 sm:grid-cols-2 lg:grid-cols-4"
          aria-busy="true"
        >
          <div className="console-skeleton h-8 rounded" />
          <div className="console-skeleton h-8 rounded" />
          <div className="console-skeleton h-8 rounded" />
          <div className="console-skeleton h-8 rounded" />
        </div>
      ) : (
        <dl className="grid grid-cols-1 gap-x-5 gap-y-2 sm:grid-cols-2 lg:grid-cols-4">
          <div className="min-w-0">
            <dt className="text-[11px] text-[var(--muted-foreground)]">
              运行态出口
            </dt>
            <dd
              className="mt-0.5 truncate font-medium text-[var(--foreground)]"
              title={effectiveEgress}
            >
              {effectiveEgress}
            </dd>
          </div>

          <div className="min-w-0">
            <dt className="text-[11px] text-[var(--muted-foreground)]">
              来源与模式
            </dt>
            <dd className="mt-0.5 truncate text-[var(--foreground)]">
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
            <dd className="mt-0.5 truncate text-[var(--foreground)] num-tabular">
              {status
                ? formatConcurrencyLabel(status.imageConcurrencyLimit)
                : '—'}
            </dd>
          </div>

          <div className="min-w-0">
            <dt className="text-[11px] text-[var(--muted-foreground)]">
              聚合视图关联
            </dt>
            <dd className="mt-0.5 truncate text-[var(--foreground)] num-tabular">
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

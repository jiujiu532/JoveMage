import {
  AlertTriangle,
  Bookmark,
  Loader2,
  Pencil,
  Power,
  RefreshCw,
  Trash2,
} from 'lucide-react'
import type { ProxyProfileRecord } from '@/contracts/console'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { cn } from '@/lib/utils'
import { maskProxyUrlForDisplay } from './proxyHelpers'
import type { ProxyDomainNotice } from './ProxyGroupsSection'

export interface ProxyProfilesSectionProps {
  profiles: readonly ProxyProfileRecord[]
  generation: number | null
  loading: boolean
  error: string | null
  canWrite: boolean
  isDemoMode: boolean
  togglingProfileId: string | null
  deletingProfileId: string | null
  actionLocked: boolean
  notice: ProxyDomainNotice | null
  onDismissNotice: () => void
  onRetryRead: () => Promise<unknown>
  onEditProfile: (
    profile: ProxyProfileRecord,
    triggerEl: HTMLElement | null,
  ) => void
  onToggleProfile: (profile: ProxyProfileRecord) => void
  onDeleteProfile: (
    profile: ProxyProfileRecord,
    triggerEl: HTMLElement | null,
  ) => void
}

export function ProxyProfilesSection({
  profiles,
  generation,
  loading,
  error,
  canWrite,
  isDemoMode,
  togglingProfileId,
  deletingProfileId,
  actionLocked,
  notice,
  onDismissNotice,
  onRetryRead,
  onEditProfile,
  onToggleProfile,
  onDeleteProfile,
}: ProxyProfilesSectionProps) {
  const hasValidGen = isValidGeneration(generation)
  const writeDisabled =
    isDemoMode || !canWrite || !hasValidGen || Boolean(error) || actionLocked

  const disabledReason = !isDemoMode
    ? error
      ? '命名代理配置列表读取失败，已禁用编辑、启停与删除操作，请先重试读取。'
      : !loading && !hasValidGen
        ? '服务端未返回有效的 proxy 域版本号（generation），已禁用命名配置写操作，请刷新后重试。'
        : null
    : null

  return (
    <Card
      aria-labelledby="proxy-profiles-heading"
      className="min-w-0 overflow-hidden"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border)] px-4 py-3">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <h2
              id="proxy-profiles-heading"
              className="text-[14px] font-semibold tracking-[-0.01em] text-[var(--foreground)]"
            >
              命名代理配置
            </h2>
            <Badge variant="neutral" className="h-5 px-1.5 text-[11px]">
              proxy 域
              {hasValidGen ? ` · v${generation}` : ' · 版本未知'}
            </Badge>
            <span className="text-[12px] text-[var(--muted-foreground)] num-tabular">
              共 {profiles.length} 项
            </span>
          </div>
          <p className="mt-0.5 text-[12px] text-[var(--muted-foreground)]">
            维护命名单代理条目并兼容历史{' '}
            <code className="font-mono-tech">profile:&lt;id&gt;</code>{' '}
            出口引用，删除同样受引用保护。
          </p>
        </div>

        {error && (
          <Button
            variant="outline"
            size="sm"
            onClick={() => void onRetryRead()}
          >
            <RefreshCw className="size-3.5" aria-hidden="true" />
            <span>重试读取</span>
          </Button>
        )}
      </div>

      <div className="space-y-3 px-4 py-4">
        {disabledReason && (
          <div
            role="alert"
            className="flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55 px-3 py-2 text-[12px] text-[var(--foreground)]"
          >
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              aria-hidden="true"
            />
            <span>{disabledReason}</span>
          </div>
        )}

        {notice && (
          <div
            role={notice.tone === 'error' ? 'alert' : 'status'}
            className={cn(
              'flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-2.5 text-[12px] text-[var(--foreground)]',
              notice.tone === 'error'
                ? 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]'
                : notice.tone === 'warning'
                  ? 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55'
                  : 'border-[var(--status-info-border)] bg-[var(--status-info-bg)]/55',
            )}
          >
            <div className="flex min-w-0 items-start gap-2">
              <AlertTriangle
                className={cn(
                  'mt-0.5 size-4 shrink-0',
                  notice.tone === 'error'
                    ? 'text-[var(--status-abnormal)]'
                    : notice.tone === 'warning'
                      ? 'text-[var(--status-limited)]'
                      : 'text-[var(--status-info)]',
                )}
                aria-hidden="true"
              />
              <span className="break-words">{notice.message}</span>
            </div>
            <div className="flex shrink-0 items-center gap-1.5">
              {notice.actionLabel && notice.onAction && (
                <Button variant="outline" size="sm" onClick={notice.onAction}>
                  {notice.actionLabel}
                </Button>
              )}
              <Button variant="ghost" size="sm" onClick={onDismissNotice}>
                知道了
              </Button>
            </div>
          </div>
        )}

        {loading && profiles.length === 0 ? (
          <div
            className="space-y-2"
            aria-busy="true"
            aria-label="正在加载命名代理配置列表"
          >
            <div className="console-skeleton h-14 rounded-lg" />
          </div>
        ) : profiles.length === 0 ? (
          <div
            aria-label="命名代理配置空状态"
            className="flex flex-col items-center justify-center py-8 text-center"
          >
            <Bookmark
              className="size-6 text-[var(--subtle-foreground)]"
              aria-hidden="true"
            />
            <p className="mt-2 text-[13.5px] font-medium text-[var(--foreground)]">
              暂无命名代理配置
            </p>
            <p className="mt-1 max-w-sm text-[12px] text-[var(--muted-foreground)]">
              如无历史 profile 引用需求，可直接使用上方代理组管理多节点出口；如需创建可点击顶部“新建命名配置”。
            </p>
          </div>
        ) : (
          <ul
            aria-label="命名代理配置列表"
            className="divide-y divide-[var(--border)] rounded-xl border border-[var(--border)] bg-[var(--canvas)]/45"
          >
            {profiles.map((profile) => {
              const maskedUrl = maskProxyUrlForDisplay(profile.proxy)
              const isToggling = togglingProfileId === profile.id
              const isDeleting = deletingProfileId === profile.id
              const rowBusy = isToggling || isDeleting

              return (
                <li
                  key={profile.id}
                  data-profile-id={profile.id}
                  className="flex min-w-0 flex-col gap-2.5 p-3.5 sm:flex-row sm:items-center sm:justify-between"
                >
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="truncate text-[13.5px] font-semibold text-[var(--foreground)]">
                        {profile.name}
                      </span>
                      <code className="font-mono-tech rounded bg-[var(--elevated)] px-1.5 py-0.5 text-[11px] text-[var(--muted-foreground)]">
                        profile:{profile.id}
                      </code>
                      <Badge variant={profile.enabled ? 'normal' : 'disabled'}>
                        {profile.enabled ? '已启用' : '已停用'}
                      </Badge>
                    </div>

                    <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[12px] text-[var(--muted-foreground)]">
                      <span
                        className="font-mono-tech min-w-0 truncate text-[11.5px]"
                        title={maskedUrl}
                      >
                        {maskedUrl || '—'}
                      </span>
                      {profile.noProxy && (
                        <>
                          <span>·</span>
                          <span className="font-mono-tech truncate text-[11.5px]">
                            no_proxy: {profile.noProxy}
                          </span>
                        </>
                      )}
                      {profile.notes && (
                        <>
                          <span>·</span>
                          <span className="truncate" title={profile.notes}>
                            {profile.notes}
                          </span>
                        </>
                      )}
                    </div>
                  </div>

                  <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={writeDisabled || rowBusy}
                      aria-label={`编辑命名配置 ${profile.name}`}
                      onClick={(event) =>
                        onEditProfile(profile, event.currentTarget)
                      }
                    >
                      <Pencil className="size-3.5" aria-hidden="true" />
                      <span>编辑</span>
                    </Button>

                    <Button
                      variant="secondary"
                      size="sm"
                      disabled={writeDisabled || rowBusy}
                      aria-busy={isToggling}
                      aria-label={`${profile.enabled ? '停用' : '启用'}命名配置 ${profile.name}`}
                      onClick={() => onToggleProfile(profile)}
                    >
                      {isToggling ? (
                        <Loader2
                          className="size-3.5 animate-spin"
                          aria-hidden="true"
                        />
                      ) : (
                        <Power className="size-3.5" aria-hidden="true" />
                      )}
                      <span>{profile.enabled ? '停用' : '启用'}</span>
                    </Button>

                    <Button
                      variant="destructive"
                      size="sm"
                      disabled={writeDisabled || rowBusy}
                      aria-busy={isDeleting}
                      aria-label={`删除命名配置 ${profile.name}`}
                      onClick={(event) =>
                        onDeleteProfile(profile, event.currentTarget)
                      }
                    >
                      {isDeleting ? (
                        <Loader2
                          className="size-3.5 animate-spin"
                          aria-hidden="true"
                        />
                      ) : (
                        <Trash2 className="size-3.5" aria-hidden="true" />
                      )}
                      <span>删除</span>
                    </Button>
                  </div>
                </li>
              )
            })}
          </ul>
        )}
      </div>
    </Card>
  )
}

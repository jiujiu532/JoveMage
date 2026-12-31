import * as React from 'react'
import {
  AlertTriangle,
  Bookmark,
  Loader2,
  MoreVertical,
  Pencil,
  RefreshCw,
  Trash2,
} from 'lucide-react'
import type { ProxyProfileRecord } from '@/contracts/console'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import { MicroCopyButton } from '@/components/console/CollapsibleErrorBar'
import { EmptyState } from '@/components/console/EmptyState'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import { cn } from '@/lib/utils'
import { maskProxyUrlForDisplay } from './proxyHelpers'
import type { ProxyDomainNotice } from './ProxyGroupsSection'

export interface ProxyProfilesSectionProps {
  profiles: readonly ProxyProfileRecord[]
  generation: number | null
  loading: boolean
  error: string | null
  canWrite: boolean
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

function ProxyProfileRowMoreMenu({
  profile,
  disabled,
  isDeleting,
  onEditProfile,
  onDeleteProfile,
}: {
  profile: ProxyProfileRecord
  disabled: boolean
  isDeleting: boolean
  onEditProfile: (
    profile: ProxyProfileRecord,
    triggerEl: HTMLElement | null,
  ) => void
  onDeleteProfile: (
    profile: ProxyProfileRecord,
    triggerEl: HTMLElement | null,
  ) => void
}) {
  const [open, setOpen] = React.useState(false)
  const triggerRef = React.useRef<HTMLButtonElement | null>(null)
  const openingModalRef = React.useRef(false)

  const handleOpenModalAction = (
    action: (
      target: ProxyProfileRecord,
      triggerEl: HTMLElement | null,
    ) => void,
  ) => {
    openingModalRef.current = true
    // 先将焦点显式移回常驻触发按钮，再关闭 Popover 并阻断 onCloseAutoFocus 回抢焦点
    triggerRef.current?.focus({ preventScroll: true })
    setOpen(false)
    action(profile, triggerRef.current)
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
          aria-busy={isDeleting || undefined}
          aria-label={`命名配置 ${profile.name} 更多操作`}
          title="更多操作"
        >
          {isDeleting ? (
            <Loader2
              className="size-3.5 animate-spin"
              strokeWidth={1.75}
              aria-hidden="true"
            />
          ) : (
            <MoreVertical
              className="size-3.5"
              strokeWidth={1.75}
              aria-hidden="true"
            />
          )}
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="end"
        sideOffset={4}
        aria-label={`命名配置 ${profile.name} 操作菜单`}
        className="w-36 p-1"
        onCloseAutoFocus={(event) => {
          if (openingModalRef.current) {
            event.preventDefault()
            openingModalRef.current = false
          }
        }}
      >
        <button
          type="button"
          className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors outline-none hover:bg-[var(--elevated)] focus-visible:bg-[var(--elevated)]"
          onClick={() => handleOpenModalAction(onEditProfile)}
        >
          <Pencil
            className="size-3.5 text-[var(--muted-foreground)]"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>编辑配置</span>
        </button>
        <button
          type="button"
          aria-label={`删除命名配置 ${profile.name}`}
          className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--err-text)] transition-colors outline-none hover:bg-[var(--err-soft)] focus-visible:bg-[var(--err-soft)]"
          onClick={() => handleOpenModalAction(onDeleteProfile)}
        >
          <Trash2
            className="size-3.5"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>删除</span>
        </button>
      </PopoverContent>
    </Popover>
  )
}

export function ProxyProfilesSection({
  profiles,
  generation,
  loading,
  error,
  canWrite,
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
    !canWrite || !hasValidGen || Boolean(error) || actionLocked

  const disabledReason = !canWrite
    ? null
    : error
      ? '命名代理配置列表读取失败，已暂停编辑、启停与删除操作，请先重试读取。'
      : !loading && !hasValidGen
        ? '服务端未返回有效的代理配置版本号，已暂停命名配置写操作，请刷新后重试。'
        : null

  return (
    <div aria-label="命名代理配置面板" className="flex min-w-0 flex-1 flex-col">
      {(error || disabledReason) && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-5 py-2.5 text-[12px] text-[var(--foreground)]"
        >
          <div className="flex min-w-0 items-start gap-2">
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>{disabledReason ?? error}</span>
          </div>
          {error && (
            <Button
              variant="outline"
              size="sm"
              onClick={() => void onRetryRead()}
            >
              <RefreshCw
                className="size-3.5"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>重试读取</span>
            </Button>
          )}
        </div>
      )}

      {notice && (
        <div
          role={notice.tone === 'error' ? 'alert' : 'status'}
          className={cn(
            'flex flex-wrap items-center justify-between gap-2 border-b px-5 py-2.5 text-[12px] text-[var(--foreground)]',
            notice.tone === 'error'
              ? 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]'
              : notice.tone === 'warning'
                ? 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45'
                : 'border-[var(--status-info-border)] bg-[var(--status-info-bg)]/45',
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
              strokeWidth={1.75}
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
          className="space-y-2 px-5 py-4"
          aria-busy="true"
          aria-label="正在加载命名代理配置列表"
        >
          <div className="console-skeleton h-14 rounded-lg" />
        </div>
      ) : profiles.length === 0 ? (
        <EmptyState
          variant="table"
          tone="neutral"
          icon={<Bookmark strokeWidth={1.75} />}
          title="暂无命名代理配置"
          description="如需复用单地址出口配置，可点击右上角「新建命名配置」添加。"
        />
      ) : (
        <ul
          aria-label="命名代理配置列表"
          className="divide-y divide-[var(--border)]"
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
                className="group flex min-w-0 flex-col gap-2.5 px-5 py-3.5 sm:flex-row sm:items-center sm:justify-between"
              >
                <div className="min-w-0 flex-1 space-y-1">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="truncate text-[13.5px] font-semibold text-[var(--foreground)]">
                      {profile.name}
                    </span>
                    <Badge variant={profile.enabled ? 'normal' : 'disabled'}>
                      {profile.enabled ? '已启用' : '已停用'}
                    </Badge>
                  </div>

                  <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-[12px] text-[var(--muted-foreground)]">
                    <span className="dk-copyable min-w-0">
                      <span
                        className="font-mono min-w-0 truncate text-[11.5px]"
                        title={maskedUrl}
                      >
                        {maskedUrl || '—'}
                      </span>
                      {maskedUrl ? (
                        <MicroCopyButton
                          value={maskedUrl}
                          label={`复制命名配置 ${profile.name} 脱敏地址`}
                          copiedText="已复制脱敏地址"
                        />
                      ) : null}
                    </span>
                    {profile.noProxy && (
                      <>
                        <span aria-hidden="true">·</span>
                        <span className="truncate text-[11.5px]">
                          直连跳过：
                          <span className="font-mono">{profile.noProxy}</span>
                        </span>
                      </>
                    )}
                    {profile.notes && (
                      <>
                        <span aria-hidden="true">·</span>
                        <span className="truncate" title={profile.notes}>
                          {profile.notes}
                        </span>
                      </>
                    )}
                  </div>
                </div>

                <div className="flex shrink-0 items-center gap-1.5">
                  <StretchSwitch
                    size="sm"
                    checked={profile.enabled}
                    pending={isToggling}
                    disabled={writeDisabled || rowBusy}
                    aria-busy={isToggling || undefined}
                    aria-label={`${profile.enabled ? '停用' : '启用'}命名配置 ${profile.name}`}
                    title={profile.enabled ? '停用命名配置' : '启用命名配置'}
                    onCheckedChange={() => onToggleProfile(profile)}
                  />

                  <Button
                    variant="ghost"
                    size="icon-sm"
                    disabled={writeDisabled || rowBusy}
                    aria-label={`编辑命名配置 ${profile.name}`}
                    title="编辑命名配置"
                    onClick={(event) =>
                      onEditProfile(profile, event.currentTarget)
                    }
                  >
                    <Pencil
                      className="size-3.5"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  </Button>

                  <ProxyProfileRowMoreMenu
                    profile={profile}
                    disabled={writeDisabled || rowBusy}
                    isDeleting={isDeleting}
                    onEditProfile={onEditProfile}
                    onDeleteProfile={onDeleteProfile}
                  />
                </div>
              </li>
            )
          })}
        </ul>
      )}
    </div>
  )
}

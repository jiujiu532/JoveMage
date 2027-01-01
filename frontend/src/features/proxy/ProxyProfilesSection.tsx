import * as React from 'react'
import {
  Activity,
  AlertTriangle,
  Bookmark,
  Loader2,
  MoreVertical,
  Pencil,
  RefreshCw,
  Trash2,
} from 'lucide-react'
import type {
  ProxyProfileRecord,
  ProxyTestInput,
  ProxyTestResult,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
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
import {
  formatProxyTestError,
  formatProxyTestResult,
  maskProxyUrlForDisplay,
  type ProxyConnectivityFeedback,
} from './proxyHelpers'
import type { ProxyDomainNotice } from './ProxyGroupsSection'

export interface ProxyProfilesSectionProps {
  profiles: readonly ProxyProfileRecord[]
  generation: number | null
  loading: boolean
  error: string | null
  canWrite: boolean
  sessionEpoch: number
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
  onTestConnectivity?: (
    input: ProxyTestInput,
    signal?: AbortSignal,
  ) => Promise<ProxyTestResult>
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
  sessionEpoch,
  togglingProfileId,
  deletingProfileId,
  actionLocked,
  notice,
  onDismissNotice,
  onRetryRead,
  onEditProfile,
  onToggleProfile,
  onDeleteProfile,
  onTestConnectivity,
}: ProxyProfilesSectionProps) {
  const [testingIds, setTestingIds] = React.useState<Record<string, boolean>>(
    {},
  )
  const [testResults, setTestResults] = React.useState<
    Record<string, ProxyConnectivityFeedback>
  >({})

  const testingRef = React.useRef<Set<string>>(new Set())
  const abortMapRef = React.useRef<Map<string, AbortController>>(new Map())
  const seqMapRef = React.useRef<Map<string, number>>(new Map())
  const mountedRef = React.useRef(true)
  const epochRef = React.useRef(sessionEpoch)

  React.useLayoutEffect(() => {
    epochRef.current = sessionEpoch
  })

  React.useEffect(() => {
    mountedRef.current = true
    const abortMap = abortMapRef.current
    const activeSet = testingRef.current
    return () => {
      mountedRef.current = false
      for (const controller of abortMap.values()) {
        controller.abort()
      }
      abortMap.clear()
      activeSet.clear()
    }
  }, [])

  const runProfileProbe = React.useCallback(
    async (profileId: string) => {
      if (!onTestConnectivity || testingRef.current.has(profileId)) return

      abortMapRef.current.get(profileId)?.abort()
      const controller = new AbortController()
      abortMapRef.current.set(profileId, controller)
      testingRef.current.add(profileId)

      const nextSeq = (seqMapRef.current.get(profileId) ?? 0) + 1
      seqMapRef.current.set(profileId, nextSeq)
      const startEpoch = epochRef.current

      setTestingIds((prev) => ({ ...prev, [profileId]: true }))

      try {
        const result = await onTestConnectivity(
          { profileId },
          controller.signal,
        )
        if (
          controller.signal.aborted ||
          !mountedRef.current ||
          epochRef.current !== startEpoch ||
          seqMapRef.current.get(profileId) !== nextSeq
        ) {
          return
        }
        setTestResults((prev) => ({
          ...prev,
          [profileId]: formatProxyTestResult(result),
        }))
      } catch (err) {
        if (
          controller.signal.aborted ||
          isAbortError(err) ||
          !mountedRef.current ||
          epochRef.current !== startEpoch ||
          seqMapRef.current.get(profileId) !== nextSeq
        ) {
          return
        }
        setTestResults((prev) => ({
          ...prev,
          [profileId]: formatProxyTestError(err),
        }))
      } finally {
        if (abortMapRef.current.get(profileId) === controller) {
          abortMapRef.current.delete(profileId)
        }
        if (seqMapRef.current.get(profileId) === nextSeq) {
          testingRef.current.delete(profileId)
          if (mountedRef.current) {
            setTestingIds((prev) => {
              if (!prev[profileId]) return prev
              const next = { ...prev }
              delete next[profileId]
              return next
            })
          }
        }
      }
    },
    [onTestConnectivity],
  )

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
    <div aria-label="命名代理配置面板" className="flex min-w-0 grow shrink-0 flex-col">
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
          description="创建单地址命名配置后，可在默认出口或账号分组中直接复用。"
          className="flex-1 justify-center"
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
            const isTesting = Boolean(testingIds[profile.id])
            const probeResult = testResults[profile.id]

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
                    {probeResult && (
                      <span
                        role="status"
                        title={
                          probeResult.ok
                            ? probeResult.maskedProxy
                              ? `${probeResult.summary}（${probeResult.maskedProxy}）`
                              : probeResult.summary
                            : probeResult.reason
                        }
                        className={cn(
                          'inline-flex max-w-full items-center gap-1 rounded-md px-1.5 py-0.5 text-[11.5px] leading-tight font-medium tabular-nums',
                          probeResult.ok
                            ? 'bg-[var(--status-normal-bg)] text-[var(--status-normal)]'
                            : 'bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]',
                        )}
                      >
                        <span
                          aria-hidden="true"
                          className={cn(
                            'size-1.5 shrink-0 rounded-full',
                            probeResult.ok
                              ? 'bg-[var(--status-normal-bar)]'
                              : 'bg-[var(--status-abnormal-bar)]',
                          )}
                        />
                        <span className="truncate max-w-[200px]">
                          {probeResult.ok
                            ? probeResult.summary
                            : `${probeResult.summary}：${probeResult.reason}`}
                        </span>
                      </span>
                    )}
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
                  {onTestConnectivity && (
                    <Button
                      type="button"
                      variant="outline"
                      size="xs"
                      disabled={isTesting || rowBusy}
                      aria-busy={isTesting || undefined}
                      aria-label={`测试命名配置 ${profile.name} 连通性`}
                      title="测试该命名配置连通性"
                      onClick={() => void runProfileProbe(profile.id)}
                      className="h-7 px-2 text-[11.5px]"
                    >
                      {isTesting ? (
                        <Loader2
                          className="size-3 animate-spin"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                      ) : (
                        <Activity
                          className="size-3"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                      )}
                      <span>{isTesting ? '测试中…' : '测速'}</span>
                    </Button>
                  )}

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

import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useForm, useWatch } from 'react-hook-form'
import {
  AlertTriangle,
  FileText,
  History,
  Info,
  Loader2,
  RefreshCw,
  ShieldAlert,
} from 'lucide-react'
import type { ApiKeyRecord, ChannelCatalogEntry } from '@/contracts/console'
import type { DrawerPagerState } from '@/hooks/useDrawerPager'
import { formatUtc8DateTime } from '@/lib/formatters'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import { cn } from '@/lib/utils'
import { CopyIconButton } from '@/components/console/CollapsibleErrorBar'
import { DrawerPagerNav } from '@/components/console/DrawerPagerNav'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { SegmentedControl } from '@/components/ui/segmented-control'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import {
  FALLBACK_CHANNEL_CATALOG,
  SINGLE_KEY_IP_POLICY_HINT,
  buildApiKeyUpdateDiff,
  createInitialKeyDraft,
  isChatgptAllowedByDraft,
  isKeyDraftDirty,
  normalizeChannelSelection,
  resolveChannelDisplayName,
  resolveChannelMode,
  restoreKeyOverlayFocus,
  validateKeyFormDraft,
  type ApiKeyPatchFields,
  type KeyChannelMode,
  type KeyFormDraft,
  type KeyRouteMode,
  type KeyWriteErrorKind,
} from './keysHelpers'

export interface KeyDrawerSession {
  readonly sessionKey: string
  readonly mode: 'create' | 'edit'
  /** 编辑/查看模式下打开瞬间冻结的记录快照，绝不被后台刷新覆盖 */
  readonly baseItem: ApiKeyRecord | null
  /** 打开瞬间冻结的密钥域版本号（0 合法） */
  readonly baseGeneration: number | null
}

export interface KeyDrawerErrorBanner {
  readonly kind: KeyWriteErrorKind
  readonly message: string
}

export interface KeyFormDrawerProps {
  session: KeyDrawerSession | null
  channels: readonly ChannelCatalogEntry[]
  channelLabelMap: ReadonlyMap<string, string>
  canManage: boolean
  isMobile: boolean
  submitting: boolean
  outcomeUnknownLocked: boolean
  drawerError: KeyDrawerErrorBanner | null
  hasUpperOverlay: boolean
  /** 本页连续翻阅状态（编辑/查看模式由宿主 useDrawerPager 提供，新建模式为 null） */
  pager?: DrawerPagerState | null
  currentDraftRef: React.MutableRefObject<KeyFormDraft | null>
  onDirtyChange: (dirty: boolean) => void
  onRequestClose: () => void
  onSubmitCreate: (draft: KeyFormDraft, baseGeneration: number) => void
  onSubmitEdit: (
    baseItem: ApiKeyRecord,
    baseGeneration: number,
    patchFields: ApiKeyPatchFields,
  ) => void
  onRefreshVerify: () => void
  onViewHistory?: (item: ApiKeyRecord) => void
  onViewCalls?: (item: ApiKeyRecord) => void
}

const ROUTE_OPTIONS: ReadonlyArray<{ value: KeyRouteMode; label: string }> = [
  { value: 'auto', label: '自动分流' },
  { value: 'web', label: '仅 Web' },
  { value: 'codex', label: '仅 Codex' },
]

interface KeyFormDrawerBodyProps {
  session: KeyDrawerSession
  channels: readonly ChannelCatalogEntry[]
  channelLabelMap: ReadonlyMap<string, string>
  canManage: boolean
  submitting: boolean
  outcomeUnknownLocked: boolean
  drawerError: KeyDrawerErrorBanner | null
  pager?: DrawerPagerState | null
  currentDraftRef: React.MutableRefObject<KeyFormDraft | null>
  onDirtyChange: (dirty: boolean) => void
  onRequestClose: () => void
  onSubmitCreate: (draft: KeyFormDraft, baseGeneration: number) => void
  onSubmitEdit: (
    baseItem: ApiKeyRecord,
    baseGeneration: number,
    patchFields: ApiKeyPatchFields,
  ) => void
  onRefreshVerify: () => void
  onViewHistory?: (item: ApiKeyRecord) => void
  onViewCalls?: (item: ApiKeyRecord) => void
}

function KeyFormDrawerBody({
  session,
  channels,
  channelLabelMap,
  canManage,
  submitting,
  outcomeUnknownLocked,
  drawerError,
  pager = null,
  currentDraftRef,
  onDirtyChange,
  onRequestClose,
  onSubmitCreate,
  onSubmitEdit,
  onRefreshVerify,
  onViewHistory,
  onViewCalls,
}: KeyFormDrawerBodyProps) {
  const isCreate = session.mode === 'create'
  const baseItem = session.baseItem
  const baseGeneration = session.baseGeneration
  const hasValidGeneration = isValidGeneration(baseGeneration)
  const isReadOnly = !canManage
  const formDisabled = isReadOnly || !hasValidGeneration || submitting

  const baselineDraft = useMemo(
    () => createInitialKeyDraft(baseItem),
    [baseItem],
  )
  const baseChannelMode = baseItem
    ? resolveChannelMode(baseItem.allowedChannels)
    : 'all'
  const supportsLegacyNone = !isCreate && baseChannelMode === 'legacy_none'

  const [submitAttempted, setSubmitAttempted] = useState(false)

  const form = useForm<KeyFormDraft>({
    defaultValues: baselineDraft,
  })

  const watched = useWatch({ control: form.control })
  const currentDraft: KeyFormDraft = useMemo(
    () => ({
      name: watched.name ?? baselineDraft.name,
      enabled: watched.enabled ?? baselineDraft.enabled,
      channelMode: watched.channelMode ?? baselineDraft.channelMode,
      selectedChannels: Array.isArray(watched.selectedChannels)
        ? (watched.selectedChannels.filter(
            (v): v is string => typeof v === 'string',
          ))
        : baselineDraft.selectedChannels,
      routeMode: watched.routeMode ?? baselineDraft.routeMode,
      ipAllowText: watched.ipAllowText ?? baselineDraft.ipAllowText,
      ipDenyText: watched.ipDenyText ?? baselineDraft.ipDenyText,
    }),
    [watched, baselineDraft],
  )

  useLayoutEffect(() => {
    currentDraftRef.current = currentDraft
  }, [currentDraft, currentDraftRef])

  const setDraftField = <K extends keyof KeyFormDraft>(
    field: K,
    value: KeyFormDraft[K],
  ) => {
    form.setValue(field, value as never, { shouldDirty: true })
    const latest = form.getValues()
    currentDraftRef.current = latest
    onDirtyChange(isKeyDraftDirty(latest, baselineDraft))
  }

  const isDirty = isKeyDraftDirty(currentDraft, baselineDraft)
  const validation = useMemo(
    () => validateKeyFormDraft(currentDraft, session.mode),
    [currentDraft, session.mode],
  )

  const editDiff = useMemo(() => {
    if (isCreate || !baseItem) return null
    return buildApiKeyUpdateDiff(currentDraft, baseItem)
  }, [isCreate, baseItem, currentDraft])

  // 合并渠道目录与当前记录可能包含的保留渠道 ID
  const channelOptions = useMemo(() => {
    const baseCatalog =
      channels.length > 0 ? channels : FALLBACK_CHANNEL_CATALOG
    const map = new Map<string, { id: string; label: string; enabled: boolean }>()
    for (const entry of baseCatalog) {
      map.set(entry.id, {
        id: entry.id,
        label: entry.name.trim() || entry.shortName.trim() || entry.id,
        enabled: entry.enabled,
      })
    }
    if (baseItem?.allowedChannels) {
      for (const chId of baseItem.allowedChannels) {
        if (!map.has(chId)) {
          map.set(chId, {
            id: chId,
            label: resolveChannelDisplayName(chId, channelLabelMap),
            enabled: true,
          })
        }
      }
    }
    return Array.from(map.values())
  }, [channels, baseItem, channelLabelMap])

  const channelModeOptions = useMemo(() => {
    const opts: Array<{ value: KeyChannelMode; label: string }> = [
      { value: 'all', label: '全部渠道' },
      { value: 'selected', label: '指定渠道' },
    ]
    if (supportsLegacyNone) {
      opts.push({ value: 'legacy_none', label: '历史零授权' })
    }
    return opts
  }, [supportsLegacyNone])

  const showRouteSection = isChatgptAllowedByDraft(currentDraft)
  const willClearStaleRoutes =
    !isCreate &&
    baseItem !== null &&
    currentDraft.channelMode !== 'legacy_none' &&
    !showRouteSection &&
    baseItem.allowedRoutes !== null &&
    baseItem.allowedRoutes.length > 0 &&
    editDiff?.patchFields.allowedChannels !== undefined

  const showNameError =
    Boolean(validation.nameError) &&
    (submitAttempted || currentDraft.name !== baselineDraft.name)
  const showChannelsError =
    Boolean(validation.channelsError) &&
    (submitAttempted || currentDraft.channelMode === 'selected')
  const showIpAllowErrors = validation.ipAllowErrors.length > 0
  const showIpDenyErrors = validation.ipDenyErrors.length > 0

  const handleToggleChannel = (channelId: string, checked: boolean) => {
    const current = normalizeChannelSelection(
      form.getValues('selectedChannels'),
    )
    const next = checked
      ? normalizeChannelSelection([...current, channelId])
      : current.filter((id) => id !== channelId)
    setDraftField('selectedChannels', next)
  }

  const handleFormSubmit = (event: React.FormEvent) => {
    event.preventDefault()
    if (formDisabled || outcomeUnknownLocked) return
    setSubmitAttempted(true)

    const draft = form.getValues()
    if (!hasValidGeneration) return

    if (isCreate) {
      const check = validateKeyFormDraft(draft, 'create')
      if (!check.valid) return
      onSubmitCreate(draft, baseGeneration)
      return
    }

    if (!baseItem) return
    const diff = buildApiKeyUpdateDiff(draft, baseItem)
    if (!diff.validation.valid) return
    if (diff.editedFields.length === 0) return
    onSubmitEdit(baseItem, baseGeneration, diff.patchFields)
  }

  const noEffectiveChangesInEdit =
    !isCreate &&
    validation.valid &&
    editDiff !== null &&
    editDiff.editedFields.length === 0

  const submitDisabled =
    formDisabled ||
    outcomeUnknownLocked ||
    (!isCreate && !isDirty) ||
    (!isCreate && noEffectiveChangesInEdit)

  return (
    <form
      onSubmit={handleFormSubmit}
      noValidate
      className="flex min-h-0 flex-1 flex-col overflow-hidden"
    >
      {/* 抽屉顶栏：纯净标题 + 本页连续翻阅控件（不暴露内部基线版本号） */}
      <div className="shrink-0 border-b border-[var(--border)] px-5 py-4 pr-12">
        <div className="flex items-start justify-between gap-2">
          <div className="min-w-0 flex-1 space-y-1">
            <DialogTitle>
              {isCreate
                ? '新建应用 API 密钥'
                : isReadOnly
                  ? '查看应用 API 密钥'
                  : '编辑应用 API 密钥'}
            </DialogTitle>
            <DialogDescription className="flex flex-wrap items-center gap-1.5 text-[12px]">
              {isCreate ? (
                <span>创建后将仅在本次弹窗展示完整密钥明文一次。</span>
              ) : baseItem ? (
                <>
                  <span>
                    ID：
                    <code className="font-mono-tech text-[11.5px] text-[var(--foreground)]">
                      {baseItem.id}
                    </code>
                  </span>
                  <CopyIconButton
                    value={baseItem.id}
                    label="复制密钥 ID"
                    copiedText="已复制密钥 ID"
                  />
                </>
              ) : null}
            </DialogDescription>
          </div>
          {!isCreate && <DrawerPagerNav pager={pager} className="shrink-0" />}
        </div>
      </div>

      {/* 抽屉滚动正文：DawmUI 去套卡平铺分区，仅以 1px 细线与垂直留白分层 */}
      <div className="console-scroll min-h-0 flex-1 overflow-y-auto px-5 py-4">
        {!isReadOnly && !hasValidGeneration && (
          <div
            role="alert"
            className="mb-4 flex items-start gap-2 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2.5 text-[12px] leading-relaxed text-[var(--foreground)]"
          >
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>
              当前密钥列表缺少有效同步版本，保存功能已暂停；请关闭抽屉并刷新列表后重试。
            </span>
          </div>
        )}

        {drawerError && (
          <div
            role="alert"
            className={cn(
              'mb-4 space-y-2 rounded-xl border px-3 py-2.5 text-[12.5px] leading-relaxed',
              drawerError.kind === 'outcome_unknown' ||
                drawerError.kind === 'secret_replay_unavailable'
                ? 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] text-[var(--foreground)]'
                : 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]',
            )}
          >
            <div className="flex items-start gap-2">
              <ShieldAlert
                className="mt-0.5 size-4 shrink-0"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>{drawerError.message}</span>
            </div>
            {(drawerError.kind === 'outcome_unknown' ||
              drawerError.kind === 'idempotency_conflict' ||
              drawerError.kind === 'secret_replay_unavailable') && (
              <div className="flex justify-end">
                <Button
                  variant="outline"
                  size="sm"
                  onClick={onRefreshVerify}
                  className="h-7 px-2.5 text-[12px]"
                >
                  <RefreshCw
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>刷新列表核验</span>
                </Button>
              </div>
            )}
          </div>
        )}

        <div className="divide-y divide-[var(--border)]">
          {/* 编辑/查看模式只读摘要（平铺无套卡） */}
          {!isCreate && baseItem && (
            <section
              aria-label="密钥只读元信息与累计调用"
              className="space-y-2.5 pb-4 text-[12px]"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-[var(--muted-foreground)]">密钥前缀</span>
                <code className="font-mono-tech rounded bg-[var(--elevated)] px-1.5 py-0.5 text-[11.5px] text-[var(--foreground)]">
                  {baseItem.keyPrefix}
                </code>
              </div>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span
                  className="text-[var(--muted-foreground)]"
                  title="按密钥历史累计调用次数"
                >
                  累计调用统计
                </span>
                <span className="font-medium text-[var(--foreground)] num-tabular">
                  共 {baseItem.usageSummary.totalCalls} 次（成功{' '}
                  {baseItem.usageSummary.successCalls} · 失败{' '}
                  {baseItem.usageSummary.failedCalls}）
                </span>
              </div>
              <dl className="grid grid-cols-3 gap-2 pt-0.5 text-[11.5px]">
                <div>
                  <dt className="text-[var(--muted-foreground)]">创建时间</dt>
                  <dd className="mt-0.5 text-[var(--foreground)] num-tabular">
                    {formatUtc8DateTime(baseItem.createdAt)}
                  </dd>
                </div>
                <div>
                  <dt className="text-[var(--muted-foreground)]">最近轮换</dt>
                  <dd className="mt-0.5 text-[var(--foreground)] num-tabular">
                    {formatUtc8DateTime(baseItem.rotatedAt)}
                  </dd>
                </div>
                <div>
                  <dt className="text-[var(--muted-foreground)]">最近使用</dt>
                  <dd className="mt-0.5 text-[var(--foreground)] num-tabular">
                    {formatUtc8DateTime(baseItem.lastUsedAt)}
                  </dd>
                </div>
              </dl>
              {(onViewCalls || onViewHistory) && (
                <div className="flex flex-wrap justify-end gap-1.5 pt-1">
                  {onViewCalls && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => onViewCalls(baseItem)}
                      className="h-7 gap-1 px-2.5 text-[12px]"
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
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => onViewHistory(baseItem)}
                      className="h-7 gap-1 px-2.5 text-[12px]"
                    >
                      <History
                        className="size-3.5"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                      <span>修改历史</span>
                    </Button>
                  )}
                </div>
              )}
            </section>
          )}

          {/* 1. 名称与启用状态（布尔开关使用真版 04-18 StretchSwitch） */}
          <section className="space-y-4 py-4 first:pt-0">
            <div className="space-y-1.5">
              <label
                htmlFor="key-form-name"
                className="block text-[12.5px] font-medium text-[var(--foreground)]"
              >
                密钥名称 <span className="text-[var(--status-abnormal)]">*</span>
              </label>
              <Input
                id="key-form-name"
                value={currentDraft.name}
                disabled={formDisabled}
                autoComplete="off"
                placeholder="例如：生产画图服务 / 移动端网关"
                aria-invalid={showNameError}
                onChange={(event) => setDraftField('name', event.target.value)}
              />
              {showNameError && (
                <p
                  role="alert"
                  className="text-[12px] text-[var(--status-abnormal)]"
                >
                  {validation.nameError}
                </p>
              )}
            </div>

            <div className="flex items-center justify-between gap-4">
              <div className="space-y-0.5">
                <label
                  htmlFor="key-form-enabled"
                  className="block text-[12.5px] font-medium text-[var(--foreground)]"
                >
                  密钥状态
                </label>
                <p className="text-[11.5px] text-[var(--muted-foreground)]">
                  {currentDraft.enabled
                    ? '已启用，可正常调用已授权渠道接口'
                    : '已禁用，调用将被拒绝但保留历史记录'}
                </p>
              </div>
              <StretchSwitch
                id="key-form-enabled"
                checked={currentDraft.enabled}
                disabled={formDisabled}
                aria-label="密钥启用状态"
                onCheckedChange={(checked) => setDraftField('enabled', checked)}
              />
            </div>
          </section>

          {/* 2. 渠道授权范围（显式三态，平铺无套卡） */}
          <section className="space-y-2.5 py-4">
            <div className="space-y-1.5">
              <span className="block text-[12.5px] font-medium text-[var(--foreground)]">
                渠道授权范围
              </span>
              <div
                className={cn(formDisabled && 'pointer-events-none opacity-60')}
              >
                <SegmentedControl
                  value={currentDraft.channelMode}
                  onValueChange={(next) => setDraftField('channelMode', next)}
                  options={channelModeOptions}
                  ariaLabel="渠道授权模式"
                />
              </div>
            </div>

            {currentDraft.channelMode === 'all' && (
              <p className="text-[12px] text-[var(--muted-foreground)]">
                允许调用当前全部已启用渠道。
              </p>
            )}

            {currentDraft.channelMode === 'legacy_none' && (
              <div
                role="note"
                className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/50 px-3 py-2 text-[12px] leading-relaxed text-[var(--foreground)]"
              >
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>
                  历史零授权（原授权渠道已全部下线，当前不可调用任何渠道）。若仅修改名称、状态或 IP 名单，保存时将维持原状，绝不会自动扩大授权；如需恢复调用权限，请切换为“全部渠道”或指定渠道。
                </span>
              </div>
            )}

            {currentDraft.channelMode === 'selected' && (
              <div className="space-y-2 pt-0.5">
                <div
                  role="group"
                  aria-label="选择允许渠道"
                  className="grid grid-cols-1 gap-1.5 sm:grid-cols-2"
                >
                  {channelOptions.map((ch) => {
                    const checked = normalizeChannelSelection(
                      currentDraft.selectedChannels,
                    ).includes(ch.id)
                    return (
                      <label
                        key={ch.id}
                        className={cn(
                          'flex items-center gap-2 rounded-lg px-2 py-1.5 text-[12.5px] transition-colors',
                          checked
                            ? 'bg-[var(--primary-soft)]/55 text-[var(--foreground)]'
                            : 'text-[var(--foreground)]',
                          formDisabled
                            ? 'cursor-not-allowed opacity-60'
                            : 'cursor-pointer hover:bg-[var(--elevated)]',
                        )}
                      >
                        <Checkbox
                          checked={checked}
                          disabled={formDisabled}
                          aria-label={`允许渠道 ${ch.label}`}
                          onCheckedChange={(val) =>
                            handleToggleChannel(ch.id, val === true)
                          }
                        />
                        <span className="truncate font-medium">{ch.label}</span>
                        {!ch.enabled && (
                          <Badge variant="disabled" className="ml-auto text-[10.5px]">
                            渠道已停用
                          </Badge>
                        )}
                      </label>
                    )
                  })}
                </div>

                {showChannelsError && (
                  <p
                    role="alert"
                    className="text-[12px] text-[var(--status-abnormal)]"
                  >
                    {validation.channelsError}
                  </p>
                )}
              </div>
            )}

            {willClearStaleRoutes && (
              <p className="flex items-start gap-1.5 text-[11.5px] text-[var(--status-info)]">
                <Info
                  className="mt-0.5 size-3.5 shrink-0"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>
                  已移除 ChatGPT 渠道授权，保存时将同步清空原有 ChatGPT 线路限制。
                </span>
              </p>
            )}
          </section>

          {/* 3. ChatGPT 执行线路（与渠道三态独立，平铺无套卡） */}
          {showRouteSection && (
            <section className="space-y-2 py-4">
              <span className="block text-[12.5px] font-medium text-[var(--foreground)]">
                ChatGPT 执行线路限制
              </span>
              <div
                className={cn(formDisabled && 'pointer-events-none opacity-60')}
              >
                <SegmentedControl
                  value={currentDraft.routeMode}
                  onValueChange={(next) => setDraftField('routeMode', next)}
                  options={ROUTE_OPTIONS}
                  ariaLabel="ChatGPT 执行线路"
                />
              </div>
              <p className="text-[11.5px] text-[var(--muted-foreground)]">
                自动分流允许按账号类型路由至 Web 或 Codex；也可固定限定单一线路。
              </p>
            </section>
          )}

          {/* 4. 单密钥 IP 访问控制（平铺无套卡，说明直接无框展示） */}
          <section className="space-y-3 py-4 last:pb-0">
            <div className="space-y-1.5">
              <span className="block text-[12.5px] font-medium text-[var(--foreground)]">
                单密钥 IP 访问控制
              </span>
              <p
                role="note"
                className="flex items-start gap-1.5 text-[11.5px] leading-relaxed text-[var(--muted-foreground)]"
              >
                <Info
                  className="mt-0.5 size-3.5 shrink-0 text-[var(--subtle-foreground)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>{SINGLE_KEY_IP_POLICY_HINT}</span>
              </p>
            </div>

            <div className="space-y-1.5">
              <label
                htmlFor="key-form-ip-allow"
                className="block text-[12px] font-medium text-[var(--foreground)]"
              >
                IP 允许名单（白名单，每行一条 IPv4 / IPv6 / CIDR）
              </label>
              <textarea
                id="key-form-ip-allow"
                rows={3}
                value={currentDraft.ipAllowText}
                disabled={formDisabled}
                spellCheck={false}
                autoComplete="off"
                aria-invalid={showIpAllowErrors}
                placeholder={'例如：\n198.51.100.0/24\n2001:db8:10::/48'}
                onChange={(event) =>
                  setDraftField('ipAllowText', event.target.value)
                }
                className={cn(
                  'font-mono-tech console-scroll w-full resize-y rounded-lg border bg-[var(--card)] px-3 py-2 text-[12px] leading-relaxed text-[var(--foreground)] placeholder:text-[var(--muted-foreground)] transition-colors focus-visible:outline-2 focus-visible:outline-[var(--focus-ring)] disabled:cursor-not-allowed disabled:opacity-50',
                  showIpAllowErrors
                    ? 'border-[var(--status-abnormal)]'
                    : 'border-[var(--border)] hover:border-[var(--border-strong)]',
                )}
              />
              {showIpAllowErrors && (
                <ul
                  role="alert"
                  aria-label="IP 允许名单校验错误"
                  className="space-y-0.5 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-2.5 py-1.5 text-[11.5px] text-[var(--status-abnormal)]"
                >
                  {validation.ipAllowErrors.map((err) => (
                    <li key={`allow-err-${err.line}`}>{err.message}</li>
                  ))}
                </ul>
              )}
            </div>

            <div className="space-y-1.5">
              <label
                htmlFor="key-form-ip-deny"
                className="block text-[12px] font-medium text-[var(--foreground)]"
              >
                IP 拒绝名单（黑名单，每行一条 IPv4 / IPv6 / CIDR）
              </label>
              <textarea
                id="key-form-ip-deny"
                rows={3}
                value={currentDraft.ipDenyText}
                disabled={formDisabled}
                spellCheck={false}
                autoComplete="off"
                aria-invalid={showIpDenyErrors}
                placeholder={'例如：\n203.0.113.42'}
                onChange={(event) =>
                  setDraftField('ipDenyText', event.target.value)
                }
                className={cn(
                  'font-mono-tech console-scroll w-full resize-y rounded-lg border bg-[var(--card)] px-3 py-2 text-[12px] leading-relaxed text-[var(--foreground)] placeholder:text-[var(--muted-foreground)] transition-colors focus-visible:outline-2 focus-visible:outline-[var(--focus-ring)] disabled:cursor-not-allowed disabled:opacity-50',
                  showIpDenyErrors
                    ? 'border-[var(--status-abnormal)]'
                    : 'border-[var(--border)] hover:border-[var(--border-strong)]',
                )}
              />
              {showIpDenyErrors && (
                <ul
                  role="alert"
                  aria-label="IP 拒绝名单校验错误"
                  className="space-y-0.5 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-2.5 py-1.5 text-[11.5px] text-[var(--status-abnormal)]"
                >
                  {validation.ipDenyErrors.map((err) => (
                    <li key={`deny-err-${err.line}`}>{err.message}</li>
                  ))}
                </ul>
              )}
            </div>
          </section>
        </div>
      </div>

      {/* 抽屉底栏（只读模式下隐藏，避免孤立关闭键与冗余提示） */}
      {!isReadOnly && (
        <div className="flex shrink-0 items-center justify-between gap-2 border-t border-[var(--border)] bg-[var(--popover)] px-5 py-3">
          <span className="text-[11.5px] text-[var(--muted-foreground)]">
            {!isCreate && editDiff && editDiff.editedFields.length > 0
              ? `已修改 ${editDiff.editedFields.length} 项`
              : isCreate
                ? '创建后将立即生成一次性完整密钥'
                : '未修改任何字段'}
          </span>

          <div className="flex items-center gap-2">
            <Button
              variant="ghost"
              size="sm"
              disabled={submitting}
              onClick={onRequestClose}
            >
              取消
            </Button>
            <Button
              type="submit"
              variant="primary"
              size="sm"
              disabled={submitDisabled}
              aria-busy={submitting}
            >
              {submitting && (
                <Loader2
                  className="size-3.5 animate-spin"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
              )}
              <span>
                {submitting
                  ? '提交中…'
                  : isCreate
                    ? '创建并签发密钥'
                    : '保存修改'}
              </span>
            </Button>
          </div>
        </div>
      )}
    </form>
  )
}

export function KeyFormDrawer({
  session,
  channels,
  channelLabelMap,
  canManage,
  isMobile,
  submitting,
  outcomeUnknownLocked,
  drawerError,
  hasUpperOverlay,
  pager = null,
  currentDraftRef,
  onDirtyChange,
  onRequestClose,
  onSubmitCreate,
  onSubmitEdit,
  onRefreshVerify,
  onViewHistory,
  onViewCalls,
}: KeyFormDrawerProps) {
  const open = session !== null
  const lastTargetIdRef = useRef<string | null>(null)
  const lastModeRef = useRef<'create' | 'edit'>('create')
  const openRef = useRef(open)
  const mountedRef = useRef(true)
  const wasOpenRef = useRef(false)
  const hadUpperOverlayRef = useRef(false)

  useLayoutEffect(() => {
    openRef.current = open
    if (session) {
      lastTargetIdRef.current = session.baseItem?.id ?? null
      lastModeRef.current = session.mode
    }
    if (open) {
      hadUpperOverlayRef.current = hasUpperOverlay
    }
  }, [open, session, hasUpperOverlay])

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  useEffect(() => {
    if (open) {
      wasOpenRef.current = true
      return
    }
    if (wasOpenRef.current) {
      wasOpenRef.current = false
      const targetId =
        lastModeRef.current === 'edit' ? lastTargetIdRef.current : null
      const preferredId =
        lastModeRef.current === 'create' ? 'keys-create-trigger' : undefined
      const closedWithUpperOverlay = hadUpperOverlayRef.current
      hadUpperOverlayRef.current = false

      if (closedWithUpperOverlay) {
        // 若与顶层确认框（如未保存守卫）同帧关闭，嵌套一次 0ms 宏任务，确保晚于顶层 Dialog 的 FocusScope(0ms) 回焦后再精准归还焦点至原行按钮
        let innerTimer: number | null = null
        const outerTimer = window.setTimeout(() => {
          innerTimer = window.setTimeout(() => {
            if (mountedRef.current && !openRef.current) {
              restoreKeyOverlayFocus(targetId, preferredId)
            }
          }, 0)
        }, 0)
        return () => {
          window.clearTimeout(outerTimer)
          if (innerTimer !== null) {
            window.clearTimeout(innerTimer)
          }
        }
      }
      restoreKeyOverlayFocus(targetId, preferredId)
    }
  }, [open])

  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) {
          if (submitting || hasUpperOverlay) return
          onRequestClose()
        }
      }}
    >
      <DialogContent
        side={isMobile ? 'bottom' : 'right'}
        hideCloseButton={submitting}
        onEscapeKeyDown={(event) => {
          if (submitting || hasUpperOverlay) {
            event.preventDefault()
          }
        }}
        onPointerDownOutside={(event) => {
          if (submitting || hasUpperOverlay) {
            event.preventDefault()
          }
        }}
        onInteractOutside={(event) => {
          if (submitting || hasUpperOverlay) {
            event.preventDefault()
          }
        }}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          restoreKeyOverlayFocus(
            lastModeRef.current === 'edit' ? lastTargetIdRef.current : null,
            lastModeRef.current === 'create' ? 'keys-create-trigger' : undefined,
          )
        }}
        className={cn(
          'p-0',
          isMobile
            ? 'h-[88dvh] max-h-[88dvh]'
            : 'w-[min(520px,100vw)]',
        )}
      >
        {session && (
          <KeyFormDrawerBody
            key={session.sessionKey}
            session={session}
            channels={channels}
            channelLabelMap={channelLabelMap}
            canManage={canManage}
            submitting={submitting}
            outcomeUnknownLocked={outcomeUnknownLocked}
            drawerError={drawerError}
            pager={pager}
            currentDraftRef={currentDraftRef}
            onDirtyChange={onDirtyChange}
            onRequestClose={onRequestClose}
            onSubmitCreate={onSubmitCreate}
            onSubmitEdit={onSubmitEdit}
            onRefreshVerify={onRefreshVerify}
            onViewHistory={onViewHistory}
            onViewCalls={onViewCalls}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

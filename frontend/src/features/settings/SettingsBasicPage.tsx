import * as React from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import {
  ArrowRight,
  HardDrive,
  KeyRound,
  LockKeyhole,
  Network,
  RefreshCw,
} from 'lucide-react'
import { clearConsoleSessionEphemeralState } from '@/components/layout/consoleRouteNav'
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
import { SearchableSelect } from '@/components/ui/searchable-select'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import type { ImageUpscaleEngine, SettingsLogLevel } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { ChangePasswordDialog } from '@/features/auth/ChangePasswordDialog'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { cn } from '@/lib/utils'
import { useSettingsConfigDomain } from './settingsConfigDomainStore'
import {
  IMAGE_UPSCALE_ENGINE_OPTIONS,
  SETTINGS_LOG_LEVEL_OPTIONS,
  formatRetentionDaysSummary,
  formatStorageModeSummary,
  parseSensitiveWordsText,
} from './settingsHelpers'
import { SettingsRow, SettingsSection } from './SettingsSectionPrimitives'
import { SettingsConfigDomainStatusBanners } from './SettingsStatusBanners'

/**
 * C06 子页 1：基础配置（`/settings/basic`）。
 * - 顶部独立安全快捷条：修改管理员密码（弹窗独立提交，绝不进入 `.dk-dirty-bar`）与跳转 `/keys`；
 * - 连接与访问（`base_url` + 只读代理/存储摘要与直达链接，绝不在此页编辑 `proxy` / `image_storage`）；
 * - 自动清理、图片任务、全局账号策略、控制台日志级别、全局附加指令与敏感词。
 */
export function SettingsBasicPage() {
  const { auth } = useConsoleServices()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [passwordOpen, setPasswordOpen] = React.useState(false)
  const [confirmRefreshOpen, setConfirmRefreshOpen] = React.useState(false)

  const {
    baseline,
    draft,
    loading,
    saving,
    isDirty,
    conflictState,
    validation,
    outcomeUnknownMessage,
    updateDraft,
    reloadSettings,
  } = useSettingsConfigDomain()

  const handleRequestRefresh = () => {
    if (isDirty || conflictState !== null) {
      setConfirmRefreshOpen(true)
      return
    }
    void reloadSettings({ preserveDraft: false })
  }

  const supportsPasswordChange = typeof auth.changePassword === 'function'
  const controlsDisabled = saving || outcomeUnknownMessage !== null
  const fieldErrors = validation?.fieldErrors ?? {}

  const handlePasswordChanged = React.useCallback(() => {
    setPasswordOpen(false)
    clearConsoleSessionEphemeralState()
    queryClient.clear()
    void runWithForcedNavigationBypass(() =>
      navigate({ to: '/login', search: {}, replace: true }),
    )
  }, [navigate, queryClient])

  const toggleLogLevel = (level: SettingsLogLevel, checked: boolean) => {
    updateDraft((prev) => {
      const next = checked
        ? Array.from(new Set([...prev.logLevels, level]))
        : prev.logLevels.filter((item) => item !== level)
      return { ...prev, logLevels: next }
    })
  }

  const sensitiveWordsCount = React.useMemo(
    () => (draft ? parseSensitiveWordsText(draft.sensitiveWordsText).length : 0),
    [draft],
  )

  return (
    <div className="w-full max-w-[840px] space-y-5 pb-20">
      {/* 独立安全快捷条：改密不进 .dk-dirty-bar、不顺带保存设置草稿 */}
      <section
        aria-label="管理员安全与密钥快捷入口"
        className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-[var(--border)] bg-[var(--card)] px-5 py-3.5 shadow-[var(--shadow-sm)]"
      >
        <div className="flex min-w-0 flex-1 items-start gap-3">
          <span
            aria-hidden="true"
            className="mt-0.5 grid size-8 shrink-0 place-items-center rounded-lg bg-[var(--primary-soft)] text-[var(--primary-text)]"
          >
            <LockKeyhole className="size-4" strokeWidth={1.75} />
          </span>
          <div className="min-w-0 space-y-0.5">
            <p className="text-[13.5px] font-semibold text-[var(--foreground)]">
              单管理员会话与独立应用密钥
            </p>
            <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
              后台采用单管理员 Cookie 会话与 CSRF 保护，修改密码为独立确认操作（不关联下方设置草稿）；外部业务调用请前往「API 密钥」管理。
            </p>
          </div>
        </div>
        <div className="flex shrink-0 flex-wrap items-center gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => void navigate({ to: '/keys', search: {} })}
          >
            <KeyRound className="size-3.5" aria-hidden="true" />
            <span>管理 API 密钥</span>
          </Button>
          {supportsPasswordChange && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => setPasswordOpen(true)}
            >
              <LockKeyhole className="size-3.5" aria-hidden="true" />
              <span>修改管理员密码</span>
            </Button>
          )}
        </div>
      </section>

      <SettingsConfigDomainStatusBanners />

      {draft && baseline && (
        <div className="space-y-5">
          {/* 1. 连接与访问 */}
          <SettingsSection
            title="连接与访问"
            description="配置图片外部访问前缀；出站代理与三通道图片存储已拆分为独立工作区，此处仅展示只读摘要。"
            badge={
              baseline.generation !== null ? (
                <Badge variant="neutral" className="num-tabular">
                  配置 v{baseline.generation}
                </Badge>
              ) : null
            }
            action={
              <Button
                type="button"
                variant="ghost"
                size="xs"
                disabled={loading || saving}
                onClick={handleRequestRefresh}
              >
                <RefreshCw
                  className={cn('size-3.5', loading && 'animate-spin')}
                  aria-hidden="true"
                />
                <span>刷新配置</span>
              </Button>
            }
          >
            <SettingsRow
              htmlFor="settings-base-url"
              label="图片访问地址（base_url）"
              description="当图片返回 URL 形式时使用的外部站点前缀，须为 http:// 或 https:// 地址，留空则按当前站点回落。"
              error={fieldErrors.baseUrl}
            >
              <Input
                id="settings-base-url"
                value={draft.baseUrl}
                disabled={controlsDisabled}
                placeholder="https://example.com"
                autoComplete="off"
                spellCheck={false}
                aria-invalid={fieldErrors.baseUrl ? 'true' : undefined}
                aria-describedby={
                  fieldErrors.baseUrl ? 'settings-base-url-error' : undefined
                }
                onChange={(e) =>
                  updateDraft((prev) => ({ ...prev, baseUrl: e.target.value }))
                }
              />
            </SettingsRow>

            <SettingsRow
              label="默认出站代理（只读摘要）"
              description="全局默认出口、备用出口、代理组与命名代理统一在「代理管理」中维护，基础配置不覆写代理字段。"
            >
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[var(--border)] bg-[var(--canvas)]/70 px-3 py-2">
                <div className="flex min-w-0 items-center gap-2 text-[12.5px]">
                  <Network
                    className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
                    aria-hidden="true"
                  />
                  <span className="truncate font-mono-tech text-[var(--foreground)]">
                    {baseline.summaries.proxyDisplay || '未配置（直连）'}
                  </span>
                </div>
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  onClick={() => void navigate({ to: '/proxy' })}
                >
                  <span>前往代理管理</span>
                  <ArrowRight className="size-3" aria-hidden="true" />
                </Button>
              </div>
            </SettingsRow>

            <SettingsRow
              label="图片存储与保留策略（只读摘要）"
              description="本地原图、WebDAV 远端原图与缩略图缓存的三通道独立保留策略及节点配置统一在「存储管理」中维护。"
            >
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[var(--border)] bg-[var(--canvas)]/70 px-3 py-2">
                <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-[12.5px]">
                  <HardDrive
                    className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
                    aria-hidden="true"
                  />
                  <span className="font-medium text-[var(--foreground)]">
                    {formatStorageModeSummary(baseline.summaries.imageStorageMode)}
                  </span>
                  <span className="text-[var(--muted-foreground)] num-tabular">
                    · 本地原图 {formatRetentionDaysSummary(baseline.summaries.localRetentionDays)}
                  </span>
                </div>
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  onClick={() => void navigate({ to: '/storage' })}
                >
                  <span>前往存储管理</span>
                  <ArrowRight className="size-3" aria-hidden="true" />
                </Button>
              </div>
            </SettingsRow>
          </SettingsSection>

          {/* 2. 自动清理 */}
          <SettingsSection
            title="自动清理"
            description="控制控制台调用日志保留周期；本地原图与 WebDAV 远端保留期请前往「存储管理」调整。"
          >
            <SettingsRow
              htmlFor="settings-log-retention-days"
              label="日志自动清理（天）"
              description="自动清理多少自然日之前的调用日志记录（仅支持 ≥ 1 的整数）。"
              restartRequired
              error={fieldErrors.logRetentionDays}
            >
              <Input
                id="settings-log-retention-days"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.logRetentionDaysInput}
                disabled={controlsDisabled}
                aria-invalid={fieldErrors.logRetentionDays ? 'true' : undefined}
                aria-describedby={
                  fieldErrors.logRetentionDays
                    ? 'settings-log-retention-days-error'
                    : undefined
                }
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    logRetentionDaysInput: e.target.value,
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              label="本地原图保留周期"
              description="当前本地原图与缩略图缓存策略由「存储管理」独立管理，修改后不与基础配置互相覆盖。"
            >
              <div className="flex flex-wrap items-center justify-between gap-2 text-[12.5px]">
                <span className="num-tabular text-[var(--foreground)]">
                  本地原图：{formatRetentionDaysSummary(baseline.summaries.localRetentionDays)}
                  {' · '}缩略图：{formatRetentionDaysSummary(baseline.summaries.thumbnailRetentionDays)}
                </span>
                <Button
                  type="button"
                  variant="link"
                  size="xs"
                  onClick={() => void navigate({ to: '/storage' })}
                  className="h-auto p-0 text-[12.5px]"
                >
                  前往「存储管理」调整
                </Button>
              </div>
            </SettingsRow>
          </SettingsSection>

          {/* 3. 图片任务 */}
          <SettingsSection
            title="图片任务"
            description="跨渠道单账号并发控制与可选本地 Lanczos 图片放大后处理。"
          >
            <SettingsRow
              htmlFor="settings-image-account-concurrency"
              label="单账号图片并发上限"
              description="限制单个上游账号同时执行的生图/编辑任务数量（≥ 1 整数）。"
              error={fieldErrors.imageAccountConcurrency}
            >
              <Input
                id="settings-image-account-concurrency"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.imageAccountConcurrencyInput}
                disabled={controlsDisabled}
                aria-invalid={
                  fieldErrors.imageAccountConcurrency ? 'true' : undefined
                }
                aria-describedby={
                  fieldErrors.imageAccountConcurrency
                    ? 'settings-image-account-concurrency-error'
                    : undefined
                }
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    imageAccountConcurrencyInput: e.target.value,
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-image-upscale-enabled"
              label="启用图片放大后处理"
              description="默认关闭。开启后按所选 Lanczos 引擎对生成结果执行本地重采样放大。"
            >
              <div className="flex items-center justify-end gap-2.5 sm:justify-start">
                <StretchSwitch
                  id="settings-image-upscale-enabled"
                  aria-label="启用图片放大后处理"
                  checked={draft.imageUpscaleEnabled}
                  disabled={controlsDisabled}
                  onCheckedChange={(checked) =>
                    updateDraft((prev) => ({
                      ...prev,
                      imageUpscaleEnabled: checked,
                    }))
                  }
                />
                <span className="text-[12.5px] text-[var(--muted-foreground)]">
                  {draft.imageUpscaleEnabled ? '已开启' : '已关闭'}
                </span>
              </div>
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-image-upscale-engine"
              label="图片放大引擎"
              description="仅在开启「启用图片放大后处理」后可切换。"
            >
              <SearchableSelect
                id="settings-image-upscale-engine"
                ariaLabel="图片放大引擎"
                value={draft.imageUpscaleEngine}
                options={IMAGE_UPSCALE_ENGINE_OPTIONS}
                disabled={controlsDisabled || !draft.imageUpscaleEnabled}
                onValueChange={(val) =>
                  updateDraft((prev) => ({
                    ...prev,
                    imageUpscaleEngine:
                      val === 'pillow_lanczos'
                        ? ('pillow_lanczos' as ImageUpscaleEngine)
                        : ('sharp_lanczos3' as ImageUpscaleEngine),
                  }))
                }
              />
            </SettingsRow>
          </SettingsSection>

          {/* 4. 账号策略（全局默认） */}
          <SettingsSection
            title="账号策略（全局默认）"
            description="当 ChatGPT / Vivify / igly 渠道页选择「跟随全局」时继承此处默认值；各渠道页可单独覆盖。"
          >
            <SettingsRow
              htmlFor="settings-auto-remove-invalid"
              label="自动移除异常账号"
              description="全局默认策略。渠道未覆盖时，对确认失效/异常的账号执行自动移除。"
              restartRequired
            >
              <div className="flex items-center justify-end gap-2.5 sm:justify-start">
                <StretchSwitch
                  id="settings-auto-remove-invalid"
                  aria-label="自动移除异常账号"
                  checked={draft.autoRemoveInvalidAccounts}
                  disabled={controlsDisabled}
                  onCheckedChange={(checked) =>
                    updateDraft((prev) => ({
                      ...prev,
                      autoRemoveInvalidAccounts: checked,
                    }))
                  }
                />
                <span className="text-[12.5px] text-[var(--muted-foreground)]">
                  {draft.autoRemoveInvalidAccounts ? '开启' : '关闭'}
                </span>
              </div>
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-auto-remove-rate-limited"
              label="自动移除额度耗尽账号"
              description="全局默认策略。仅在远程明确确认图片额度或积分归零时触发，各渠道页可单独覆盖。"
              restartRequired
            >
              <div className="flex items-center justify-end gap-2.5 sm:justify-start">
                <StretchSwitch
                  id="settings-auto-remove-rate-limited"
                  aria-label="自动移除额度耗尽账号"
                  checked={draft.autoRemoveRateLimitedAccounts}
                  disabled={controlsDisabled}
                  onCheckedChange={(checked) =>
                    updateDraft((prev) => ({
                      ...prev,
                      autoRemoveRateLimitedAccounts: checked,
                    }))
                  }
                />
                <span className="text-[12.5px] text-[var(--muted-foreground)]">
                  {draft.autoRemoveRateLimitedAccounts ? '开启' : '关闭'}
                </span>
              </div>
            </SettingsRow>
          </SettingsSection>

          {/* 5. 控制台日志级别 */}
          <SettingsSection
            title="控制台日志级别"
            description="选择服务端控制台输出的日志级别；全不选时运行时自动回落默认 info / warning / error。"
          >
            <SettingsRow
              label="启用级别"
              description="可同时勾选多项日志级别。"
              stacked
            >
              <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-4">
                {SETTINGS_LOG_LEVEL_OPTIONS.map((opt) => {
                  const checked = draft.logLevels.includes(opt.value)
                  const checkId = `settings-log-level-${opt.value}`
                  return (
                    <label
                      key={opt.value}
                      htmlFor={checkId}
                      className={cn(
                        'flex cursor-pointer items-start gap-2.5 rounded-lg border px-3 py-2.5 transition-colors',
                        checked
                          ? 'border-[var(--primary-soft-border)] bg-[var(--primary-soft)]/50'
                          : 'border-[var(--border)] bg-[var(--canvas)]/60 hover:bg-[var(--hover)]',
                        controlsDisabled && 'cursor-not-allowed opacity-60',
                      )}
                    >
                      <Checkbox
                        id={checkId}
                        checked={checked}
                        disabled={controlsDisabled}
                        onCheckedChange={(state) =>
                          toggleLogLevel(opt.value, state === true)
                        }
                        className="mt-0.5"
                      />
                      <span className="min-w-0 space-y-0.5">
                        <span className="block font-mono-tech text-[12.5px] font-semibold text-[var(--foreground)]">
                          {opt.label}
                        </span>
                        <span className="block text-[11px] leading-snug text-[var(--muted-foreground)]">
                          {opt.desc}
                        </span>
                      </span>
                    </label>
                  )
                })}
              </div>
              {draft.logLevels.length === 0 && (
                <p
                  role="note"
                  className="mt-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-3 py-2 text-[12px] text-[var(--foreground)]"
                >
                  当前未勾选任何日志级别，保存后运行时将自动回落默认{' '}
                  <code className="font-mono-tech">info / warning / error</code>。
                </p>
              )}
            </SettingsRow>
          </SettingsSection>

          {/* 6. 全局附加指令与敏感词 */}
          <SettingsSection
            title="全局附加指令与敏感词"
            description="可选的全局生图提示词前置约束与请求敏感词拦截名单。"
          >
            <SettingsRow
              htmlFor="settings-global-system-prompt"
              label="全局附加提示词（global_system_prompt）"
              description="可选，附加到生图请求之前作为全局风格或约束指令。"
              stacked
            >
              <textarea
                id="settings-global-system-prompt"
                rows={4}
                value={draft.globalSystemPrompt}
                disabled={controlsDisabled}
                placeholder="可选：填写全局前置提示词约束"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    globalSystemPrompt: e.target.value,
                  }))
                }
                className="w-full rounded-lg border border-[var(--border-strong)] bg-[var(--canvas)] px-3 py-2 text-[13px] leading-relaxed text-[var(--foreground)] placeholder:text-[var(--subtle-foreground)] focus:border-[var(--primary)] focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] disabled:cursor-not-allowed disabled:opacity-60"
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-sensitive-words"
              label="敏感词列表（sensitive_words）"
              description="每行填写一个敏感词，命中即直接拒绝对应出图请求；空行会自动忽略。"
              hint={`当前有效词条数：${sensitiveWordsCount} 条`}
              stacked
            >
              <textarea
                id="settings-sensitive-words"
                rows={4}
                value={draft.sensitiveWordsText}
                disabled={controlsDisabled}
                placeholder={'每行一个敏感词，例如：\n违禁词示例'}
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    sensitiveWordsText: e.target.value,
                  }))
                }
                className="w-full rounded-lg border border-[var(--border-strong)] bg-[var(--canvas)] px-3 py-2 text-[13px] leading-relaxed text-[var(--foreground)] placeholder:text-[var(--subtle-foreground)] focus:border-[var(--primary)] focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] disabled:cursor-not-allowed disabled:opacity-60"
              />
            </SettingsRow>
          </SettingsSection>
        </div>
      )}

      {/* 独立修改管理员密码弹窗：完全不进 .dk-dirty-bar，关闭/卸载/pagehide 自动清密 */}
      {supportsPasswordChange && (
        <ChangePasswordDialog
          open={passwordOpen}
          onOpenChange={setPasswordOpen}
          onPasswordChanged={handlePasswordChanged}
        />
      )}

      {/* 脏态刷新二次确认弹窗 */}
      <Dialog open={confirmRefreshOpen} onOpenChange={setConfirmRefreshOpen}>
        <DialogContent className="w-[min(420px,calc(100vw-24px))] p-6">
          <DialogTitle className="text-[16px] font-semibold text-[var(--foreground)]">
            确认重新加载系统配置？
          </DialogTitle>
          <DialogDescription className="mt-2 text-[13px] leading-relaxed text-[var(--muted-foreground)]">
            当前存在未保存的设置更改，重新加载将丢弃配置域各子页的草稿内容。
          </DialogDescription>
          <div className="mt-5 flex justify-end gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => setConfirmRefreshOpen(false)}
            >
              取消
            </Button>
            <Button
              type="button"
              variant="destructive"
              size="sm"
              onClick={() => {
                setConfirmRefreshOpen(false)
                void reloadSettings({ preserveDraft: false })
              }}
            >
              放弃草稿并刷新
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </div>
  )
}

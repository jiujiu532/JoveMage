import { useNavigate } from '@tanstack/react-router'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { SearchableSelect } from '@/components/ui/searchable-select'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import { cn } from '@/lib/utils'
import { SettingsChannelSwitcher } from './SettingsChannelSwitcher'
import { useSettingsConfigDomain } from './settingsConfigDomainStore'
import {
  IGLY_DEFAULT_MODEL_SUGGESTIONS,
  TRI_STATE_POLICY_OPTIONS,
  modeToTriState,
  triStateToMode,
  type SettingsChannelTabId,
} from './settingsHelpers'
import { SettingsRow, SettingsSection } from './SettingsSectionPrimitives'
import { SettingsConfigDomainStatusBanners } from './SettingsStatusBanners'

/**
 * C06 子页 4：igly 渠道设置（`/settings/channels/igly`）。
 * 严格仅写入 `channels.igly.*`，严禁写入任何平铺 `igly_*` 键。
 */
export function SettingsIglyPage() {
  const navigate = useNavigate()
  const {
    baseline,
    draft,
    saving,
    validation,
    outcomeUnknownMessage,
    updateDraft,
  } = useSettingsConfigDomain()

  const controlsDisabled = saving || outcomeUnknownMessage !== null
  const fieldErrors = validation?.fieldErrors ?? {}

  const handleChannelSwitch = (next: SettingsChannelTabId) => {
    if (next === 'igly') return
    if (next === 'chatgpt') {
      void navigate({ to: '/settings/channels/chatgpt' })
      return
    }
    void navigate({ to: '/settings/channels/vivify' })
  }

  return (
    <div className="w-full max-w-[840px] space-y-5 pb-20">
      <SettingsChannelSwitcher
        value="igly"
        onChange={handleChannelSwitch}
        disabled={saving}
      />

      <SettingsConfigDomainStatusBanners />

      {draft && baseline && (
        <div className="space-y-5">
          {/* 1. 渠道开关 */}
          <SettingsSection
            title="igly 渠道状态"
            description="igly.ai 独立图像渠道（Credits 积分计量，支持 8 款 igly-* 同步/排队文生图模型，不支持参考图编辑）。"
            badge={
              <Badge variant={draft.igly.enabled ? 'normal' : 'disabled'}>
                {draft.igly.enabled ? '已启用' : '已停用'}
              </Badge>
            }
          >
            <SettingsRow
              htmlFor="settings-igly-enabled"
              label="启用 igly 渠道"
              description={
                draft.igly.enabled
                  ? '已启用：调度 igly 账号池并在 /v1/models 中暴露 igly-* 文生图模型。'
                  : '已停用：不调度 igly 账号，也不对外暴露 igly-* 模型。'
              }
            >
              <div className="flex items-center justify-end gap-2.5 sm:justify-start">
                <StretchSwitch
                  id="settings-igly-enabled"
                  aria-label="启用 igly 渠道"
                  checked={draft.igly.enabled}
                  disabled={controlsDisabled}
                  onCheckedChange={(checked) =>
                    updateDraft((prev) => ({
                      ...prev,
                      igly: { ...prev.igly, enabled: checked },
                    }))
                  }
                />
                <span className="text-[12.5px] text-[var(--muted-foreground)]">
                  {draft.igly.enabled ? '开启' : '关闭'}
                </span>
              </div>
            </SettingsRow>
          </SettingsSection>

          {/* 2. 图像生成配置 */}
          <SettingsSection
            title="图像生成配置"
            description="严格写入 channels.igly.*（无平铺键）；支持同步或排队文生图，edit 请求直接 400 拒绝且零出站。"
          >
            <SettingsRow
              htmlFor="settings-igly-gen-timeout"
              label="生成超时（秒）"
              description="单次 igly 生图从提交到拿到结果的最长等待秒数（≥ 1 整数，默认 180）。"
              error={fieldErrors['igly.genTimeoutSec']}
            >
              <Input
                id="settings-igly-gen-timeout"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.igly.genTimeoutSecInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    igly: {
                      ...prev.igly,
                      genTimeoutSecInput: e.target.value,
                    },
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-igly-poll-interval"
              label="轮询间隔（秒）"
              description="排队任务查询上游状态的轮询间隔（≥ 1 整数，默认 2）。"
              error={fieldErrors['igly.pollIntervalSec']}
            >
              <Input
                id="settings-igly-poll-interval"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.igly.pollIntervalSecInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    igly: {
                      ...prev.igly,
                      pollIntervalSecInput: e.target.value,
                    },
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-igly-retry-max"
              label="最大重试次数"
              description="遇到单号积分不足或会话失效等可轮换错误时的最大换号重试次数（≥ 1 整数，默认 3）。"
              error={fieldErrors['igly.retryMaxAttempts']}
            >
              <Input
                id="settings-igly-retry-max"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.igly.retryMaxAttemptsInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    igly: {
                      ...prev.igly,
                      retryMaxAttemptsInput: e.target.value,
                    },
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-igly-default-model"
              label="默认模型（default_model）"
              description="igly 渠道默认模型 ID（默认 igly-nano-banana-2）；可点击下方常用建议快速填入，也允许手动输入其他合法模型 ID。"
              error={fieldErrors['igly.defaultModel']}
              stacked
            >
              <Input
                id="settings-igly-default-model"
                value={draft.igly.defaultModel}
                disabled={controlsDisabled}
                placeholder="igly-nano-banana-2"
                autoComplete="off"
                spellCheck={false}
                className="font-mono-tech"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    igly: { ...prev.igly, defaultModel: e.target.value },
                  }))
                }
              />
              <div
                role="group"
                aria-label="igly 推荐模型快捷选择"
                className="flex flex-wrap gap-1.5 pt-1"
              >
                {IGLY_DEFAULT_MODEL_SUGGESTIONS.map((modelId) => {
                  const active = draft.igly.defaultModel.trim() === modelId
                  return (
                    <button
                      key={modelId}
                      type="button"
                      disabled={controlsDisabled}
                      onClick={() =>
                        updateDraft((prev) => ({
                          ...prev,
                          igly: { ...prev.igly, defaultModel: modelId },
                        }))
                      }
                      className={cn(
                        'font-mono-tech cursor-pointer rounded-md border px-2 py-0.5 text-[11.5px] transition-colors disabled:cursor-not-allowed disabled:opacity-50',
                        active
                          ? 'border-[var(--primary-soft-border)] bg-[var(--primary-soft)] font-semibold text-[var(--primary-text)]'
                          : 'border-[var(--border)] bg-[var(--canvas)] text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
                      )}
                    >
                      {modelId}
                    </button>
                  )
                })}
              </div>
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-igly-base-url"
              label="站点 Base URL"
              description="igly 上游服务根地址（须为有效 http:// 或 https:// 地址，默认 https://igly.ai）。"
              error={fieldErrors['igly.baseUrl']}
            >
              <Input
                id="settings-igly-base-url"
                value={draft.igly.baseUrl}
                disabled={controlsDisabled}
                placeholder="https://igly.ai"
                autoComplete="off"
                spellCheck={false}
                className="font-mono-tech"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    igly: { ...prev.igly, baseUrl: e.target.value },
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-igly-credits-ttl"
              label="余额有效期（分钟）"
              description="积分缓存超过该时长后视为待刷新，调度或探活时经 /api/trpc/credits.getBalance 刷新余额（≥ 1 整数，默认 30）。"
              error={fieldErrors['igly.creditsTtlMinutes']}
            >
              <Input
                id="settings-igly-credits-ttl"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.igly.creditsTtlMinutesInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    igly: {
                      ...prev.igly,
                      creditsTtlMinutesInput: e.target.value,
                    },
                  }))
                }
              />
            </SettingsRow>
          </SettingsSection>

          {/* 3. 账号策略 */}
          <SettingsSection
            title="账号策略"
            description="写入 channels.igly.*；选择「跟随全局」时继承基础配置里的全局默认账号策略。"
          >
            <SettingsRow
              htmlFor="settings-igly-auto-remove-invalid"
              label="自动移除异常账号"
              description={`当前全局默认：${draft.autoRemoveInvalidAccounts ? '开启' : '关闭'}。`}
            >
              <SearchableSelect
                id="settings-igly-auto-remove-invalid"
                ariaLabel="igly 自动移除异常账号"
                value={triStateToMode(draft.igly.autoRemoveInvalid)}
                options={TRI_STATE_POLICY_OPTIONS}
                disabled={controlsDisabled}
                onValueChange={(val) =>
                  updateDraft((prev) => ({
                    ...prev,
                    igly: {
                      ...prev.igly,
                      autoRemoveInvalid: modeToTriState(val),
                    },
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-igly-auto-remove-exhausted"
              label="自动移除额度耗尽账号"
              description={`当前全局默认：${draft.autoRemoveRateLimitedAccounts ? '开启' : '关闭'}。`}
            >
              <SearchableSelect
                id="settings-igly-auto-remove-exhausted"
                ariaLabel="igly 自动移除额度耗尽账号"
                value={triStateToMode(draft.igly.autoRemoveExhausted)}
                options={TRI_STATE_POLICY_OPTIONS}
                disabled={controlsDisabled}
                onValueChange={(val) =>
                  updateDraft((prev) => ({
                    ...prev,
                    igly: {
                      ...prev.igly,
                      autoRemoveExhausted: modeToTriState(val),
                    },
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-igly-probe-interval"
              label="探活间隔（分钟）"
              description="写入 channels.igly.probe_interval_minutes（≥ 1 整数，默认 30）。"
              error={fieldErrors['igly.probeIntervalMinutes']}
            >
              <Input
                id="settings-igly-probe-interval"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.igly.probeIntervalMinutesInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    igly: {
                      ...prev.igly,
                      probeIntervalMinutesInput: e.target.value,
                    },
                  }))
                }
              />
            </SettingsRow>
          </SettingsSection>
        </div>
      )}
    </div>
  )
}

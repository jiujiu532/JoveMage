import { useNavigate } from '@tanstack/react-router'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { SearchableSelect } from '@/components/ui/searchable-select'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import { cn } from '@/lib/utils'
import { SettingsChannelSwitcher } from './SettingsChannelSwitcher'
import { useSettingsConfigDomain } from './settingsConfigDomainStore'
import {
  TRI_STATE_POLICY_OPTIONS,
  VIVIFY_DEFAULT_MODEL_SUGGESTIONS,
  modeToTriState,
  triStateToMode,
  type SettingsChannelTabId,
} from './settingsHelpers'
import { SettingsRow, SettingsSection } from './SettingsSectionPrimitives'
import { SettingsConfigDomainStatusBanners } from './SettingsStatusBanners'

/**
 * C06 子页 3：Vivify 渠道设置（`/settings/channels/vivify`）。
 * 统一仅写入 `channels.vivify.*`（严禁写入平铺旧键 `vivify_*`）。
 */
export function SettingsVivifyPage() {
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
    if (next === 'vivify') return
    if (next === 'chatgpt') {
      void navigate({ to: '/settings/channels/chatgpt' })
      return
    }
    void navigate({ to: '/settings/channels/igly' })
  }

  return (
    <div className="w-full max-w-[840px] space-y-5 pb-20">
      <SettingsChannelSwitcher
        value="vivify"
        onChange={handleChannelSwitch}
        disabled={saving}
      />

      <SettingsConfigDomainStatusBanners />

      {draft && baseline && (
        <div className="space-y-5">
          {/* 1. 渠道开关 */}
          <SettingsSection
            title="Vivify 渠道状态"
            description="vivify.video 独立图像渠道（Credits 积分计量，支持 8 款 vivify-* 文生图模型，不支持参考图编辑）。"
            badge={
              <Badge variant={draft.vivify.enabled ? 'normal' : 'disabled'}>
                {draft.vivify.enabled ? '已启用' : '已停用'}
              </Badge>
            }
          >
            <SettingsRow
              htmlFor="settings-vivify-enabled"
              label="启用 Vivify 渠道"
              description={
                draft.vivify.enabled
                  ? '已启用：调度 vivify 账号池并在 /v1/models 中暴露 vivify-* 文生图模型。'
                  : '已停用：不调度 vivify 账号，也不对外暴露 vivify-* 模型。'
              }
            >
              <div className="flex items-center justify-end gap-2.5 sm:justify-start">
                <StretchSwitch
                  id="settings-vivify-enabled"
                  aria-label="启用 Vivify 渠道"
                  checked={draft.vivify.enabled}
                  disabled={controlsDisabled}
                  onCheckedChange={(checked) =>
                    updateDraft((prev) => ({
                      ...prev,
                      vivify: { ...prev.vivify, enabled: checked },
                    }))
                  }
                />
                <span className="text-[12.5px] text-[var(--muted-foreground)]">
                  {draft.vivify.enabled ? '开启' : '关闭'}
                </span>
              </div>
            </SettingsRow>
          </SettingsSection>

          {/* 2. 图像生成配置 */}
          <SettingsSection
            title="图像生成配置"
            description="统一写入 channels.vivify.*；积分参考消耗：1K=6 / 2K=10 / 4K=16。edit 请求直接 400 拒绝且零出站。"
          >
            <SettingsRow
              htmlFor="settings-vivify-gen-timeout"
              label="生成超时（秒）"
              description="单次 Vivify 生图任务从提交到拿到结果的最长等待秒数（≥ 1 整数，默认 180）。"
              error={fieldErrors['vivify.genTimeoutSec']}
            >
              <Input
                id="settings-vivify-gen-timeout"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.vivify.genTimeoutSecInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    vivify: {
                      ...prev.vivify,
                      genTimeoutSecInput: e.target.value,
                    },
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-vivify-poll-interval"
              label="轮询间隔（秒）"
              description="查询上游任务状态的轮询间隔（≥ 1 整数，默认 2）。"
              error={fieldErrors['vivify.pollIntervalSec']}
            >
              <Input
                id="settings-vivify-poll-interval"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.vivify.pollIntervalSecInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    vivify: {
                      ...prev.vivify,
                      pollIntervalSecInput: e.target.value,
                    },
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-vivify-retry-max"
              label="最大重试次数"
              description="遇到可轮换错误（如额度不足或会话失效）时的最大换号重试次数（≥ 1 整数，默认 3）。"
              error={fieldErrors['vivify.retryMaxAttempts']}
            >
              <Input
                id="settings-vivify-retry-max"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.vivify.retryMaxAttemptsInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    vivify: {
                      ...prev.vivify,
                      retryMaxAttemptsInput: e.target.value,
                    },
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-vivify-default-model"
              label="默认模型（default_model）"
              description="Vivify 渠道默认模型 ID（默认 vivify-gpt-image-2）；可点击下方常用建议快速填入，也允许手动输入其他合法模型 ID。"
              error={fieldErrors['vivify.defaultModel']}
              stacked
            >
              <Input
                id="settings-vivify-default-model"
                value={draft.vivify.defaultModel}
                disabled={controlsDisabled}
                placeholder="vivify-gpt-image-2"
                autoComplete="off"
                spellCheck={false}
                className="font-mono-tech"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    vivify: { ...prev.vivify, defaultModel: e.target.value },
                  }))
                }
              />
              <div
                role="group"
                aria-label="Vivify 推荐模型快捷选择"
                className="flex flex-wrap gap-1.5 pt-1"
              >
                {VIVIFY_DEFAULT_MODEL_SUGGESTIONS.map((modelId) => {
                  const active = draft.vivify.defaultModel.trim() === modelId
                  return (
                    <button
                      key={modelId}
                      type="button"
                      disabled={controlsDisabled}
                      onClick={() =>
                        updateDraft((prev) => ({
                          ...prev,
                          vivify: { ...prev.vivify, defaultModel: modelId },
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
              htmlFor="settings-vivify-base-url"
              label="站点 Base URL"
              description="Vivify 上游服务根地址（须为有效 http:// 或 https:// 地址，默认 https://vivify.video）。"
              error={fieldErrors['vivify.baseUrl']}
            >
              <Input
                id="settings-vivify-base-url"
                value={draft.vivify.baseUrl}
                disabled={controlsDisabled}
                placeholder="https://vivify.video"
                autoComplete="off"
                spellCheck={false}
                className="font-mono-tech"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    vivify: { ...prev.vivify, baseUrl: e.target.value },
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-vivify-credits-ttl"
              label="余额有效期（分钟）"
              description="积分缓存超过该时长后视为待刷新，调度或探活时重新拉取余额（≥ 1 整数，默认 30）。"
              error={fieldErrors['vivify.creditsTtlMinutes']}
            >
              <Input
                id="settings-vivify-credits-ttl"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.vivify.creditsTtlMinutesInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    vivify: {
                      ...prev.vivify,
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
            description="写入 channels.vivify.*；探活余额低于最低出图成本（6 积分）会标记为限流。"
          >
            <SettingsRow
              htmlFor="settings-vivify-auto-remove-invalid"
              label="自动移除异常账号"
              description={`当前全局默认：${draft.autoRemoveInvalidAccounts ? '开启' : '关闭'}。`}
            >
              <SearchableSelect
                id="settings-vivify-auto-remove-invalid"
                ariaLabel="Vivify 自动移除异常账号"
                value={triStateToMode(draft.vivify.autoRemoveInvalid)}
                options={TRI_STATE_POLICY_OPTIONS}
                disabled={controlsDisabled}
                onValueChange={(val) =>
                  updateDraft((prev) => ({
                    ...prev,
                    vivify: {
                      ...prev.vivify,
                      autoRemoveInvalid: modeToTriState(val),
                    },
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-vivify-auto-remove-exhausted"
              label="自动移除额度耗尽账号"
              description={`当前全局默认：${draft.autoRemoveRateLimitedAccounts ? '开启' : '关闭'}。`}
            >
              <SearchableSelect
                id="settings-vivify-auto-remove-exhausted"
                ariaLabel="Vivify 自动移除额度耗尽账号"
                value={triStateToMode(draft.vivify.autoRemoveExhausted)}
                options={TRI_STATE_POLICY_OPTIONS}
                disabled={controlsDisabled}
                onValueChange={(val) =>
                  updateDraft((prev) => ({
                    ...prev,
                    vivify: {
                      ...prev.vivify,
                      autoRemoveExhausted: modeToTriState(val),
                    },
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-vivify-probe-interval"
              label="探活间隔（分钟）"
              description="写入 channels.vivify.probe_interval_minutes（≥ 1 整数，默认 30）。"
              error={fieldErrors['vivify.probeIntervalMinutes']}
            >
              <Input
                id="settings-vivify-probe-interval"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.vivify.probeIntervalMinutesInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    vivify: {
                      ...prev.vivify,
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

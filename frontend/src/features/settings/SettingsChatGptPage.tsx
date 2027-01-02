import { useNavigate } from '@tanstack/react-router'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { SearchableSelect } from '@/components/ui/searchable-select'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import { SettingsChannelSwitcher } from './SettingsChannelSwitcher'
import { useSettingsConfigDomain } from './settingsConfigDomainStore'
import {
  TRI_STATE_POLICY_OPTIONS,
  modeToTriState,
  triStateToMode,
  type SettingsChannelTabId,
} from './settingsHelpers'
import { SettingsRow, SettingsSection } from './SettingsSectionPrimitives'
import { SettingsConfigDomainStatusBanners } from './SettingsStatusBanners'

/**
 * C06 子页 2：ChatGPT 渠道设置（`/settings/channels/chatgpt`）。
 * 覆盖模型与线路热配置（Web / Codex）、单号每日软上限、三态账号策略 + 双写探活间隔、出图节奏与会话确认。
 */
export function SettingsChatGptPage() {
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
    if (next === 'chatgpt') return
    if (next === 'vivify') {
      void navigate({ to: '/settings/channels/vivify' })
      return
    }
    void navigate({ to: '/settings/channels/igly' })
  }

  return (
    <div className="w-full max-w-[840px] space-y-5 pb-20">
      <SettingsChannelSwitcher
        value="chatgpt"
        onChange={handleChannelSwitch}
        disabled={saving}
      />

      <SettingsConfigDomainStatusBanners />

      {draft && baseline && (
        <div className="space-y-5">
          {/* 1. 模型与线路配置 */}
          <SettingsSection
            title="模型与线路配置"
            description="ChatGPT 为主体默认渠道，支持 Web / Codex 自动分流、文生图与多参考图编辑。"
            badge={<Badge variant="info">主体渠道 · Web / Codex</Badge>}
          >
            <SettingsRow
              htmlFor="settings-chatgpt-image-model-name"
              label="对外生图模型名称（image_model_name）"
              description="对外 /v1/models 与 /v1/images/* 暴露的 ChatGPT 模型 ID；留空默认回落 gpt-image-2.6，禁止使用他渠道或已删渠道前缀。"
              error={fieldErrors.imageModelName}
            >
              <Input
                id="settings-chatgpt-image-model-name"
                value={draft.imageModelName}
                disabled={controlsDisabled}
                placeholder="gpt-image-2.6"
                autoComplete="off"
                spellCheck={false}
                aria-invalid={fieldErrors.imageModelName ? 'true' : undefined}
                aria-describedby={
                  fieldErrors.imageModelName
                    ? 'settings-chatgpt-image-model-name-error'
                    : undefined
                }
                className="font-mono-tech"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    imageModelName: e.target.value,
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-upstream-model"
              label="网页端上游模型（default_upstream_model_name）"
              description="ChatGPT Web 线路发送给上游的模型参数，留空默认 auto。"
              error={fieldErrors.defaultUpstreamModelName}
            >
              <Input
                id="settings-chatgpt-upstream-model"
                value={draft.defaultUpstreamModelName}
                disabled={controlsDisabled}
                placeholder="auto"
                autoComplete="off"
                spellCheck={false}
                className="font-mono-tech"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    defaultUpstreamModelName: e.target.value,
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-codex-model"
              label="Codex 编排模型（image_codex_model）"
              description="Codex 线路顶层编排模型名称，默认 gpt-6-luna。"
              error={fieldErrors.imageCodexModel}
            >
              <Input
                id="settings-chatgpt-codex-model"
                value={draft.imageCodexModel}
                disabled={controlsDisabled}
                placeholder="gpt-6-luna"
                autoComplete="off"
                spellCheck={false}
                className="font-mono-tech"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    imageCodexModel: e.target.value,
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-codex-image-model"
              label="Codex 画图模型（image_codex_image_model）"
              description="Codex 线路内部调用画图工具实际使用的模型，默认 gpt-image-2.6。"
              error={fieldErrors.imageCodexImageModel}
            >
              <Input
                id="settings-chatgpt-codex-image-model"
                value={draft.imageCodexImageModel}
                disabled={controlsDisabled}
                placeholder="gpt-image-2.6"
                autoComplete="off"
                spellCheck={false}
                className="font-mono-tech"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    imageCodexImageModel: e.target.value,
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-codex-timeout"
              label="Codex 生图超时（秒）"
              description="Codex 线路单次生图或编辑任务最长等待秒数，允许范围 30–3600 整数，默认 1200。"
              error={fieldErrors.imageCodexTimeoutSecs}
            >
              <Input
                id="settings-chatgpt-codex-timeout"
                type="number"
                inputMode="numeric"
                min={30}
                max={3600}
                step={1}
                value={draft.imageCodexTimeoutSecsInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    imageCodexTimeoutSecsInput: e.target.value,
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-daily-limit"
              label="单号每日生图软上限"
              description="按北京时间自然日统计单账号生图次数软上限，0 表示不限制（仅按上游限流动态冷却）。"
              error={fieldErrors.imageAccountDailyLimit}
            >
              <Input
                id="settings-chatgpt-daily-limit"
                type="number"
                inputMode="numeric"
                min={0}
                step={1}
                value={draft.imageAccountDailyLimitInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    imageAccountDailyLimitInput: e.target.value,
                  }))
                }
              />
            </SettingsRow>
          </SettingsSection>

          {/* 2. 账号策略 */}
          <SettingsSection
            title="账号策略"
            description="写入 channels.chatgpt.*；选择「跟随全局」时继承基础配置里的全局默认账号策略。"
          >
            <SettingsRow
              htmlFor="settings-chatgpt-auto-remove-invalid"
              label="自动移除异常账号"
              description={`当前全局默认：${draft.autoRemoveInvalidAccounts ? '开启' : '关闭'}。渠道级设置优先于全局默认。`}
            >
              <SearchableSelect
                id="settings-chatgpt-auto-remove-invalid"
                ariaLabel="ChatGPT 自动移除异常账号"
                value={triStateToMode(draft.chatgptAutoRemoveInvalid)}
                options={TRI_STATE_POLICY_OPTIONS}
                disabled={controlsDisabled}
                onValueChange={(val) =>
                  updateDraft((prev) => ({
                    ...prev,
                    chatgptAutoRemoveInvalid: modeToTriState(val),
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-auto-remove-exhausted"
              label="自动移除额度耗尽账号"
              description={`当前全局默认：${draft.autoRemoveRateLimitedAccounts ? '开启' : '关闭'}。建议 ChatGPT 保持跟随全局或关闭以避免误删。`}
            >
              <SearchableSelect
                id="settings-chatgpt-auto-remove-exhausted"
                ariaLabel="ChatGPT 自动移除额度耗尽账号"
                value={triStateToMode(draft.chatgptAutoRemoveExhausted)}
                options={TRI_STATE_POLICY_OPTIONS}
                disabled={controlsDisabled}
                onValueChange={(val) =>
                  updateDraft((prev) => ({
                    ...prev,
                    chatgptAutoRemoveExhausted: modeToTriState(val),
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-probe-interval"
              label="探活间隔（分钟）"
              description="定时探活与额度刷新间隔（≥ 1 整数）；保存时同步写入 refresh_account_interval_minute 与 channels.chatgpt.probe_interval_minutes。"
              restartRequired
              error={fieldErrors.chatgptProbeInterval}
            >
              <Input
                id="settings-chatgpt-probe-interval"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.chatgptProbeIntervalInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    chatgptProbeIntervalInput: e.target.value,
                  }))
                }
              />
            </SettingsRow>
          </SettingsSection>

          {/* 3. 出图节奏与确认 */}
          <SettingsSection
            title="出图节奏与确认"
            description="控制 ChatGPT Web 线路的轮询等待节奏、SSE 流超时、结果稳定二次确认及官网会话清理。"
          >
            <SettingsRow
              htmlFor="settings-chatgpt-poll-initial-wait"
              label="轮询首轮等待（秒）"
              description="提交生图任务后首次轮询前的等待秒数（≥ 0 整数，默认 10）。"
              error={fieldErrors.imagePollInitialWaitSecs}
            >
              <Input
                id="settings-chatgpt-poll-initial-wait"
                type="number"
                inputMode="numeric"
                min={0}
                step={1}
                value={draft.imagePollInitialWaitSecsInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    imagePollInitialWaitSecsInput: e.target.value,
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-poll-interval"
              label="轮询间隔（秒）"
              description="两次轮询上游生图状态之间的间隔秒数（≥ 1 整数，默认 5）。"
              error={fieldErrors.imagePollIntervalSecs}
            >
              <Input
                id="settings-chatgpt-poll-interval"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.imagePollIntervalSecsInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    imagePollIntervalSecsInput: e.target.value,
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-poll-timeout"
              label="图片轮询超时（秒）"
              description="等待上游返回图片结果的最长轮询时间（≥ 1 整数，默认 300）。"
              error={fieldErrors.imagePollTimeoutSecs}
            >
              <Input
                id="settings-chatgpt-poll-timeout"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.imagePollTimeoutSecsInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    imagePollTimeoutSecsInput: e.target.value,
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-stream-timeout"
              label="上游流超时（秒）"
              description="限制 ChatGPT 生图 SSE 流最长等待时间（≥ 1 整数，默认 300）。"
              error={fieldErrors.imageStreamTimeoutSecs}
            >
              <Input
                id="settings-chatgpt-stream-timeout"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.imageStreamTimeoutSecsInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    imageStreamTimeoutSecsInput: e.target.value,
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-timeout-retry"
              label="超时继续等待（秒）"
              description="主超时后追加等待上游落盘结果的宽限秒数（≥ 1 整数，默认 30）。"
              error={fieldErrors.imageTimeoutRetrySecs}
            >
              <Input
                id="settings-chatgpt-timeout-retry"
                type="number"
                inputMode="numeric"
                min={1}
                step={1}
                value={draft.imageTimeoutRetrySecsInput}
                disabled={controlsDisabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    imageTimeoutRetrySecsInput: e.target.value,
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-settle-enabled"
              label="图片二次确认机制"
              description="拿到图片结果后额外等待指定秒数复查一次，减少图片尚未稳定时提前返回。"
            >
              <div className="flex items-center justify-end gap-2.5 sm:justify-start">
                <StretchSwitch
                  id="settings-chatgpt-settle-enabled"
                  aria-label="图片二次确认机制"
                  checked={draft.imageSettleEnabled}
                  disabled={controlsDisabled}
                  onCheckedChange={(checked) =>
                    updateDraft((prev) => ({
                      ...prev,
                      imageSettleEnabled: checked,
                    }))
                  }
                />
                <span className="text-[12.5px] text-[var(--muted-foreground)]">
                  {draft.imageSettleEnabled ? '已开启' : '已关闭'}
                </span>
              </div>
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-settle-secs"
              label="二次确认等待（秒）"
              description="启用二次确认后的复查等待时长（≥ 0.5 数值，默认 5）。"
              error={fieldErrors.imageSettleSecs}
            >
              <Input
                id="settings-chatgpt-settle-secs"
                type="number"
                inputMode="decimal"
                min={0.5}
                step={0.5}
                value={draft.imageSettleSecsInput}
                disabled={controlsDisabled || !draft.imageSettleEnabled}
                className="num-tabular dawm-no-spinner"
                onChange={(e) =>
                  updateDraft((prev) => ({
                    ...prev,
                    imageSettleSecsInput: e.target.value,
                  }))
                }
              />
            </SettingsRow>

            <SettingsRow
              htmlFor="settings-chatgpt-remove-conv"
              label="图片成功后删除官网会话"
              description="默认关闭。仅在图片成功落盘后尝试隐藏 ChatGPT 官网 conversation；清理失败仅记日志，不影响返回结果。"
            >
              <div className="flex items-center justify-end gap-2.5 sm:justify-start">
                <StretchSwitch
                  id="settings-chatgpt-remove-conv"
                  aria-label="图片成功后删除官网会话"
                  checked={draft.imageRemoveConversationAfterResult}
                  disabled={controlsDisabled}
                  onCheckedChange={(checked) =>
                    updateDraft((prev) => ({
                      ...prev,
                      imageRemoveConversationAfterResult: checked,
                    }))
                  }
                />
                <span className="text-[12.5px] text-[var(--muted-foreground)]">
                  {draft.imageRemoveConversationAfterResult ? '已开启' : '已关闭'}
                </span>
              </div>
            </SettingsRow>
          </SettingsSection>
        </div>
      )}
    </div>
  )
}

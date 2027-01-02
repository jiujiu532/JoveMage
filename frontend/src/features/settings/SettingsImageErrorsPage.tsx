import { Badge } from '@/components/ui/badge'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import { useSettingsConfigDomain } from './settingsConfigDomainStore'
import { IMAGE_ERROR_MESSAGE_FIELDS } from './settingsHelpers'
import { SettingsRow, SettingsSection } from './SettingsSectionPrimitives'
import { SettingsConfigDomainStatusBanners } from './SettingsStatusBanners'

/**
 * C06 子页 6：图片错误提示（`/settings/image-errors`）。
 * - 友好错误开关 `image_error_friendly_enabled`；
 * - 11 个固定场景错误文案（未开启开关时全部文本框禁用，`text_reply` 说明 `{text}` 占位符语义）。
 */
export function SettingsImageErrorsPage() {
  const {
    baseline,
    draft,
    saving,
    outcomeUnknownMessage,
    updateDraft,
  } = useSettingsConfigDomain()

  const controlsDisabled = saving || outcomeUnknownMessage !== null

  return (
    <div className="w-full max-w-[840px] space-y-5 pb-20">
      <SettingsConfigDomainStatusBanners />

      {draft && baseline && (
        <div className="space-y-5">
          <SettingsSection
            title="错误提示友好化开关"
            description="关闭时按网关脱敏规则继续返回上游原始错误；开启后按下方 11 类场景映射为友好中文提示。"
            badge={
              <Badge
                variant={draft.imageErrorFriendlyEnabled ? 'normal' : 'disabled'}
              >
                {draft.imageErrorFriendlyEnabled ? '已开启' : '已关闭'}
              </Badge>
            }
          >
            <SettingsRow
              htmlFor="settings-image-error-friendly-enabled"
              label="启用图片错误提示友好化"
              description="覆盖额度耗尽、无可用账号、轮询超时、上游断流、连接失败及文本无图等场景。"
            >
              <div className="flex items-center justify-end gap-2.5 sm:justify-start">
                <StretchSwitch
                  id="settings-image-error-friendly-enabled"
                  aria-label="启用图片错误提示友好化"
                  checked={draft.imageErrorFriendlyEnabled}
                  disabled={controlsDisabled}
                  onCheckedChange={(checked) =>
                    updateDraft((prev) => ({
                      ...prev,
                      imageErrorFriendlyEnabled: checked,
                    }))
                  }
                />
                <span className="text-[12.5px] text-[var(--muted-foreground)]">
                  {draft.imageErrorFriendlyEnabled ? '已开启' : '已关闭'}
                </span>
              </div>
            </SettingsRow>
          </SettingsSection>

          <SettingsSection
            title="自定义场景错误文案（共 11 项）"
            description={
              draft.imageErrorFriendlyEnabled
                ? '留空某项时保存将自动回落系统默认提示文案。'
                : '当前未开启友好化开关，下方文本框已只读禁用；开启开关后即可编辑。'
            }
          >
            <div className="grid grid-cols-1 gap-4 py-4 md:grid-cols-2">
              {IMAGE_ERROR_MESSAGE_FIELDS.map((item) => {
                const inputId = `settings-image-error-msg-${item.key}`
                return (
                  <div key={item.key} className="space-y-1.5">
                    <div className="flex items-center justify-between gap-2">
                      <label
                        htmlFor={inputId}
                        className="text-[13px] font-medium text-[var(--foreground)]"
                      >
                        {item.label}
                      </label>
                      <code className="font-mono-tech text-[11px] text-[var(--subtle-foreground)]">
                        {item.key}
                      </code>
                    </div>
                    <textarea
                      id={inputId}
                      rows={3}
                      value={draft.imageErrorMessages[item.key]}
                      placeholder={item.placeholder}
                      disabled={
                        controlsDisabled || !draft.imageErrorFriendlyEnabled
                      }
                      onChange={(e) => {
                        const nextText = e.target.value
                        updateDraft((prev) => ({
                          ...prev,
                          imageErrorMessages: {
                            ...prev.imageErrorMessages,
                            [item.key]: nextText,
                          },
                        }))
                      }}
                      className="w-full rounded-lg border border-[var(--border-strong)] bg-[var(--canvas)] px-3 py-2 text-[13px] leading-relaxed text-[var(--foreground)] placeholder:text-[var(--subtle-foreground)] focus:border-[var(--primary)] focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] disabled:cursor-not-allowed disabled:opacity-55"
                    />
                    {item.help && (
                      <p className="text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
                        {item.help}
                      </p>
                    )}
                  </div>
                )
              })}
            </div>
          </SettingsSection>
        </div>
      )}
    </div>
  )
}

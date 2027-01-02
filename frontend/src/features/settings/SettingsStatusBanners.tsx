import {
  AlertTriangle,
  CheckCircle2,
  Loader2,
  RefreshCw,
  ShieldAlert,
} from 'lucide-react'
import { Button } from '@/components/ui/button'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import { cn } from '@/lib/utils'
import { useSettingsConfigDomain } from './settingsConfigDomainStore'

/**
 * 配置域 5 子页共享状态横幅与加载/错误骨架：
 * - 延迟 150ms 骨架屏 / 首载失败态（提供手动重试，绝不渲染假空表单）；
 * - 缺少有效版本号禁写提醒；
 * - outcomeUnknown 持久化核对告警条（绝不自动重发）；
 * - 409 generation_conflict 脱敏差异表与双操作按钮（无「强制覆盖」）；
 * - 校验错误摘要（role="alert"，支持一键跳至报错栏目与控件）；
 * - 保存成功/需重启/降级（apply_mode / degraded）真实反馈条。
 */
export function SettingsConfigDomainStatusBanners() {
  const {
    baseline,
    draft,
    loading,
    loadError,
    saving,
    hasValidGeneration,
    validation,
    saveFeedback,
    conflictState,
    outcomeUnknownMessage,
    showValidationSummary,
    reloadSettings,
    retryLoadConflictLatest,
    discardDraftAndLoadLatest,
    reapplyChangesOnLatest,
    refreshAfterOutcomeUnknown,
    jumpToValidationIssue,
  } = useSettingsConfigDomain()

  const showSkeleton = useDelayedLoading(loading && !draft)

  if (showSkeleton) {
    return (
      <div
        aria-label="正在加载系统设置"
        className="space-y-4"
      >
        <div className="console-skeleton h-20 rounded-xl" />
        <div className="console-skeleton h-48 rounded-xl" />
        <div className="console-skeleton h-40 rounded-xl" />
      </div>
    )
  }

  if (loadError && !draft) {
    return (
      <div
        role="alert"
        className="flex flex-col items-center justify-center gap-3 rounded-xl border border-[var(--border)] bg-[var(--card)] px-6 py-12 text-center"
      >
        <AlertTriangle
          className="size-8 text-[var(--status-abnormal)]"
          aria-hidden="true"
        />
        <div className="space-y-1">
          <p className="text-[14.5px] font-semibold text-[var(--foreground)]">
            加载系统设置失败
          </p>
          <p className="text-[12.5px] text-[var(--muted-foreground)]">
            {loadError}
          </p>
        </div>
        <Button
          type="button"
          variant="primary"
          size="sm"
          onClick={() => void reloadSettings({ preserveDraft: false })}
        >
          <RefreshCw className="size-3.5" aria-hidden="true" />
          <span>重新加载</span>
        </Button>
      </div>
    )
  }

  if (!draft || !baseline) {
    return null
  }

  return (
    <div className="space-y-3">
      {/* 0. 已有草稿时二次刷新失败的非破坏性行内告警（保留旧值并锁定保存） */}
      {loadError && (
        <div
          role="alert"
          data-slot="settings-refresh-error-banner"
          className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 px-4 py-3 text-[12.5px]"
        >
          <div className="flex min-w-0 flex-1 items-start gap-2.5">
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
            <div className="min-w-0 space-y-0.5">
              <p className="font-semibold text-[var(--foreground)]">
                刷新系统配置失败，已保留当前页面内容并暂锁保存
              </p>
              <p className="break-words text-[var(--muted-foreground)]">
                {loadError}
              </p>
            </div>
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={loading}
            onClick={() => void reloadSettings({ preserveDraft: true })}
          >
            <RefreshCw
              className={cn('size-3.5', loading && 'animate-spin')}
              aria-hidden="true"
            />
            <span>重试刷新</span>
          </Button>
        </div>
      )}

      {/* 1. 缺少合法版本号保护提示 */}
      {!hasValidGeneration && (
        <div
          role="alert"
          className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 px-4 py-3 text-[12.5px]"
        >
          <div className="flex min-w-0 items-start gap-2.5">
            <ShieldAlert
              className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
            <div className="space-y-0.5">
              <p className="font-semibold text-[var(--foreground)]">
                缺少有效配置版本号，已禁用保存
              </p>
              <p className="text-[var(--muted-foreground)]">
                服务端未返回合法的非负整数版本号，为避免覆盖并发变更已锁定保存，请刷新最新配置。
              </p>
            </div>
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={loading}
            onClick={() => void reloadSettings({ preserveDraft: false })}
          >
            <RefreshCw className="size-3.5" aria-hidden="true" />
            <span>刷新最新配置</span>
          </Button>
        </div>
      )}

      {/* 2. outcomeUnknown 持久化核对告警条（严禁自动重发） */}
      {outcomeUnknownMessage && (
        <div
          role="alert"
          data-slot="settings-outcome-unknown-banner"
          className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/60 px-4 py-3 text-[12.5px]"
        >
          <div className="flex min-w-0 flex-1 items-start gap-2.5">
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              aria-hidden="true"
            />
            <div className="min-w-0 space-y-0.5">
              <p className="font-semibold text-[var(--foreground)]">
                保存结果待确认，已停止自动重发
              </p>
              <p className="break-words text-[var(--muted-foreground)]">
                {outcomeUnknownMessage}
              </p>
            </div>
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={loading}
            onClick={() => void refreshAfterOutcomeUnknown()}
          >
            <RefreshCw
              className={cn('size-3.5', loading && 'animate-spin')}
              aria-hidden="true"
            />
            <span>刷新核对最新配置</span>
          </Button>
        </div>
      )}

      {/* 3. 409 generation_conflict 保稿差异条（严禁强制覆盖与静默重提） */}
      {conflictState && (
        <div
          role="alert"
          data-slot="settings-conflict-banner"
          className="space-y-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-4 py-3.5 text-[12.5px]"
        >
          <div className="flex items-start gap-2.5">
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              aria-hidden="true"
            />
            <div className="min-w-0 flex-1 space-y-1">
              <p className="font-semibold text-[var(--foreground)]">
                检测到配置版本冲突（409 generation_conflict），已保留您的本地草稿
              </p>
              <p className="text-[var(--muted-foreground)]">
                当前编辑基于 v{conflictState.previousGeneration}
                {conflictState.latestSnapshot &&
                isValidGeneration(conflictState.latestSnapshot.generation)
                  ? `，服务端最新已更新至 v${conflictState.latestSnapshot.generation}`
                  : conflictState.conflictGenerationHint !== null
                    ? `，服务端当前版本为 v${conflictState.conflictGenerationHint}`
                    : ''}
                。系统不会强制覆盖或静默重试，请核对下方脱敏差异后决定下一步。
              </p>
            </div>
          </div>

          {conflictState.loadingLatest ? (
            <div className="flex items-center gap-2 pl-6 text-[12px] text-[var(--muted-foreground)]">
              <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
              <span>正在拉取服务端最新配置以比对差异…</span>
            </div>
          ) : conflictState.latestLoadError ? (
            <div className="flex flex-wrap items-center gap-2 pl-6">
              <span className="text-[12px] text-[var(--status-abnormal)]">
                拉取最新服务端配置失败：{conflictState.latestLoadError}
              </span>
              <Button
                type="button"
                variant="outline"
                size="xs"
                onClick={() => void retryLoadConflictLatest()}
              >
                重新拉取最新配置
              </Button>
            </div>
          ) : conflictState.latestSnapshot ? (
            <div className="space-y-2.5 pl-6">
              {conflictState.diffs.length > 0 ? (
                <div className="overflow-x-auto rounded-lg border border-[var(--border)] bg-[var(--card)]">
                  <table className="w-full border-collapse text-left text-[12px]">
                    <thead>
                      <tr className="border-b border-[var(--border)] text-[var(--muted-foreground)]">
                        <th className="px-3 py-1.5 font-medium">配置项</th>
                        <th className="px-3 py-1.5 font-medium">差异类型</th>
                        <th className="px-3 py-1.5 font-medium">本地草稿</th>
                        <th className="px-3 py-1.5 font-medium">服务端最新</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-[var(--border)]">
                      {conflictState.diffs.map((item) => (
                        <tr key={item.key}>
                          <td className="px-3 py-1.5 font-medium text-[var(--foreground)]">
                            {item.label}
                          </td>
                          <td className="px-3 py-1.5">
                            <span
                              className={cn(
                                'inline-flex rounded px-1.5 py-0.5 text-[11px] font-medium',
                                item.status === 'both_changed' &&
                                  'bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]',
                                item.status === 'local_only' &&
                                  'bg-[var(--primary-soft)] text-[var(--primary-text)]',
                                item.status === 'server_only' &&
                                  'bg-[var(--muted)] text-[var(--muted-foreground)]',
                              )}
                            >
                              {item.status === 'both_changed'
                                ? '双方均改'
                                : item.status === 'local_only'
                                  ? '仅本地修改'
                                  : '仅服务端变更'}
                            </span>
                          </td>
                          <td className="px-3 py-1.5 text-[var(--foreground)]">
                            {item.localValue}
                          </td>
                          <td className="px-3 py-1.5 text-[var(--muted-foreground)]">
                            {item.latestServerValue}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              ) : (
                <p className="text-[12px] text-[var(--muted-foreground)]">
                  本域可编辑字段未发现与其他管理员的直接字段冲突（可能是代理、存储或备份等其他配置域更新了版本号）。
                </p>
              )}

              <div className="flex flex-wrap items-center gap-2">
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={saving}
                  onClick={discardDraftAndLoadLatest}
                >
                  放弃草稿加载最新
                </Button>
                <Button
                  type="button"
                  variant="primary"
                  size="sm"
                  disabled={
                    saving ||
                    !isValidGeneration(conflictState.latestSnapshot.generation)
                  }
                  onClick={() => void reapplyChangesOnLatest()}
                >
                  {saving ? '重新提交中…' : '基于最新版本重新应用改动'}
                </Button>
              </div>
            </div>
          ) : null}
        </div>
      )}

      {/* 4. 多字段校验错误摘要（点击可跳转对应子页与控件） */}
      {showValidationSummary && validation && !validation.valid && (
        <div
          role="alert"
          data-slot="settings-validation-summary"
          className="space-y-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/50 px-4 py-3 text-[12.5px]"
        >
          <div className="flex items-center gap-2 font-semibold text-[var(--foreground)]">
            <ShieldAlert
              className="size-4 shrink-0 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
            <span>存在 {validation.issues.length} 项配置校验未通过，请修正后再保存</span>
          </div>
          <ul className="space-y-1 pl-6 text-[12px]">
            {validation.issues.map((issue) => (
              <li key={issue.fieldKey} className="list-disc">
                <button
                  type="button"
                  onClick={() =>
                    jumpToValidationIssue(issue.section, issue.fieldId)
                  }
                  className="cursor-pointer text-left text-[var(--foreground)] underline-offset-2 hover:underline"
                >
                  {issue.message}
                </button>
              </li>
            ))}
          </ul>
        </div>
      )}

      {/* 5. 保存反馈（严格区分 hot / restart_required / degraded / error） */}
      {saveFeedback && (
        <div
          role={saveFeedback.tone === 'error' ? 'alert' : 'status'}
          data-slot="settings-save-feedback"
          data-apply-mode={saveFeedback.applyMode ?? ''}
          data-degraded={saveFeedback.degraded ? 'true' : 'false'}
          className={cn(
            'flex items-start gap-2.5 rounded-xl border px-4 py-3 text-[12.5px]',
            saveFeedback.tone === 'success' &&
              'border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/55',
            saveFeedback.tone === 'warning' &&
              'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55',
            saveFeedback.tone === 'error' &&
              'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55',
          )}
        >
          {saveFeedback.tone === 'success' ? (
            <CheckCircle2
              className="mt-0.5 size-4 shrink-0 text-[var(--status-normal)]"
              aria-hidden="true"
            />
          ) : saveFeedback.tone === 'warning' ? (
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              aria-hidden="true"
            />
          ) : (
            <ShieldAlert
              className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
          )}
          <div className="min-w-0 flex-1 space-y-1">
            <p className="font-semibold text-[var(--foreground)]">
              {saveFeedback.message}
            </p>
            {saveFeedback.details?.map((detail, idx) => (
              <p key={idx} className="text-[12px] text-[var(--muted-foreground)]">
                {detail}
              </p>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}

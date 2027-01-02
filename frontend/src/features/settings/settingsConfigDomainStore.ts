import * as React from 'react'
import type {
  SettingsApplyMode,
  SystemSettingsSnapshot,
} from '@/contracts/console'
import type {
  BuildSettingsDeltaResult,
  SettingsConflictDiffItem,
  SettingsDraft,
  SettingsSubRoutePath,
  SettingsValidationResult,
} from './settingsHelpers'

export interface SettingsSaveFeedback {
  readonly tone: 'success' | 'warning' | 'error'
  readonly applyMode?: SettingsApplyMode
  readonly degraded?: boolean
  readonly message: string
  readonly details?: readonly string[]
}

export interface SettingsConflictState {
  readonly message: string
  readonly previousGeneration: number
  readonly conflictGenerationHint: number | null
  readonly oldBaseline: SystemSettingsSnapshot
  readonly loadingLatest: boolean
  readonly latestSnapshot: SystemSettingsSnapshot | null
  readonly latestLoadError: string
  readonly diffs: readonly SettingsConflictDiffItem[]
}

export interface SettingsConfigDomainContextValue {
  readonly baseline: SystemSettingsSnapshot | null
  readonly draft: SettingsDraft | null
  readonly loading: boolean
  readonly loadError: string
  readonly saving: boolean
  readonly hasValidGeneration: boolean
  readonly validation: SettingsValidationResult | null
  readonly delta: BuildSettingsDeltaResult | null
  readonly dirtyCount: number
  readonly isDirty: boolean
  readonly saveFeedback: SettingsSaveFeedback | null
  readonly conflictState: SettingsConflictState | null
  readonly outcomeUnknownMessage: string | null
  readonly showValidationSummary: boolean
  readonly updateDraft: (updater: (prev: SettingsDraft) => SettingsDraft) => void
  readonly resetDraft: () => void
  readonly reloadSettings: (options?: {
    preserveDraft?: boolean
  }) => Promise<SystemSettingsSnapshot | null>
  readonly saveSettings: () => Promise<boolean>
  readonly retryLoadConflictLatest: () => Promise<void>
  readonly discardDraftAndLoadLatest: () => void
  readonly reapplyChangesOnLatest: () => Promise<boolean>
  readonly refreshAfterOutcomeUnknown: () => Promise<void>
  readonly jumpToValidationIssue: (
    section: SettingsSubRoutePath,
    fieldId: string,
  ) => void
}

export const SettingsConfigDomainContext =
  React.createContext<SettingsConfigDomainContextValue | null>(null)

export function useSettingsConfigDomain(): SettingsConfigDomainContextValue {
  const ctx = React.useContext(SettingsConfigDomainContext)
  if (!ctx) {
    throw new Error(
      'useSettingsConfigDomain 必须在 SettingsConfigDomainProvider 内使用',
    )
  }
  return ctx
}

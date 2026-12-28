import { ref, type Ref } from 'vue'
import { accountsApi } from '@/api/accounts'
import { statsApi, useAccountsSummaryState } from '@/api/stats'
import { useConfirmDialog } from '@/composables/useConfirmDialog'
import { useToast } from '@/composables/useToast'
import {
  IMPORT_BATCH_SIZE,
  classifyCookieOrSessionCredential,
  dedupeStructuredChatGPTAccounts,
  normalizeErrorMessage,
  parseCPAJsonAccounts,
  parseSessionJsonAccounts,
  parseTokenLines,
  uniqueTokens,
  type SetErrorFn,
  type StructuredChatGPTAccountImport,
} from './accountPageShared'

export type AccountImportMode =
  | 'access_token'
  | 'session_json'
  | 'cpa_json'
  | 'vivify_credential'
  | 'igly_credential'

export type CookieCredentialFieldMode = 'auto' | 'session_token' | 'cookie'

export type UseAccountImportOptions = {
  setError: SetErrorFn
  loadData: (options?: { silentErrorToast?: boolean }) => Promise<void>
  openLocalProgress: (title: string, total: number) => void
  updateLocalProgress: (patch: {
    processed?: number
    done?: boolean
    error?: string | null
    total?: number
  }) => void
  localStopRequested: Ref<boolean>
}

/**
 * 多模式账号导入：ChatGPT（Web / Codex 线路）+ Vivify（Session Token / Cookie）+ igly（Session Token / Cookie）。
 */
export function useAccountImport(options: UseAccountImportOptions) {
  const {
    setError,
    loadData,
    openLocalProgress,
    updateLocalProgress,
    localStopRequested,
  } = options
  const toast = useToast()
  const confirmDialog = useConfirmDialog()

  const importBusy = ref(false)
  const showImportModal = ref(false)
  const importMode = ref<AccountImportMode>('access_token')
  const chatgptImportLine = ref<'web' | 'codex'>('web')
  const credentialFieldMode = ref<CookieCredentialFieldMode>('auto')
  const manualTokenText = ref('')
  const sessionJsonText = ref('')
  const vivifyCredentialText = ref('')
  const iglyCredentialText = ref('')

  const chatgptLineOptions = [
    { label: 'ChatGPT · Web 线路 (web)', value: 'web' },
    { label: 'ChatGPT · Codex 线路 (codex)', value: 'codex' },
  ] as const

  const credentialFieldModeOptions = [
    { label: '自动识别（Session Token 或 Cookie）', value: 'auto' },
    { label: '按 Session Token 导入', value: 'session_token' },
    { label: '按完整 Cookie 导入', value: 'cookie' },
  ] as const

  /** 侧栏分组：三渠道独立分列，保持各自真实的 source_type / channel_id */
  const importModeSections: Array<{
    key: string
    title: string
    options: Array<{ label: string; value: AccountImportMode }>
  }> = [
    {
      key: 'chatgpt',
      title: 'ChatGPT',
      options: [
        { label: '导入 Access Token', value: 'access_token' },
        { label: '导入 Session JSON', value: 'session_json' },
        { label: '导入 CPA JSON 文件', value: 'cpa_json' },
      ],
    },
    {
      key: 'vivify',
      title: 'Vivify',
      options: [
        { label: '导入 Session / Cookie', value: 'vivify_credential' },
      ],
    },
    {
      key: 'igly',
      title: 'igly',
      options: [
        { label: '导入 Session / Cookie', value: 'igly_credential' },
      ],
    },
  ]

  const importModeOptions = importModeSections.flatMap((section) => section.options)

  function setImportMode(mode: AccountImportMode) {
    importMode.value = mode
  }

  async function openImportModal(mode: AccountImportMode = 'access_token') {
    showImportModal.value = true
    setImportMode(mode)
  }

  function closeImportModal() {
    if (importBusy.value) return
    showImportModal.value = false
  }

  async function importStructuredChatGPTBatch(
    records: StructuredChatGPTAccountImport[],
    sourceType: 'web' | 'codex',
    title: string,
  ) {
    const normalizedAccounts = dedupeStructuredChatGPTAccounts(records)
    if (!normalizedAccounts.length) {
      toast.warning('没有可导入的 Access Token')
      return
    }

    const lineLabel = sourceType === 'codex' ? 'ChatGPT Codex 线路' : 'ChatGPT Web 线路'
    const withRefreshCount = normalizedAccounts.filter((item) => Boolean(item.refresh_token)).length
    const refreshHint = withRefreshCount > 0 ? `（其中 ${withRefreshCount} 个含 refresh_token 续期凭据）` : ''
    const confirmed = await confirmDialog.ask({
      title,
      message: `即将导入 ${normalizedAccounts.length} 个账号至「${lineLabel}」（source_type=${sourceType}）${refreshHint}。是否继续？`,
      confirmText: '确认导入',
      cancelText: '取消',
    })
    if (!confirmed) return

    importBusy.value = true
    openLocalProgress(title, normalizedAccounts.length)
    let addedCount = 0
    let skippedCount = 0
    let refreshedCount = 0
    let processed = 0
    const errors: string[] = []
    try {
      for (let index = 0; index < normalizedAccounts.length; index += IMPORT_BATCH_SIZE) {
        if (localStopRequested.value) break
        const batch = normalizedAccounts.slice(index, index + IMPORT_BATCH_SIZE)
        try {
          const result = await accountsApi.importAccounts(
            batch.map((record) => ({
              ...record,
              access_token: record.access_token,
              channel_id: 'chatgpt',
              type: record.type || (sourceType === 'codex' ? 'plus' : 'free'),
              source_type: sourceType,
            })),
            sourceType,
            { refresh: true, returnItems: false },
          )
          addedCount += Number(result.added || 0)
          skippedCount += Number(result.skipped || 0)
          refreshedCount += Number(result.refreshed || 0)
          errors.push(...(Array.isArray(result.errors) ? result.errors.filter(Boolean) : []))
        } catch (error) {
          errors.push(`${batch[0]?.access_token?.slice(0, 6) || '-'}... 等 ${batch.length} 个账号：${normalizeErrorMessage(error)}`)
        } finally {
          processed = Math.min(normalizedAccounts.length, processed + batch.length)
          updateLocalProgress({ total: normalizedAccounts.length, processed, done: processed >= normalizedAccounts.length })
        }
      }

      await loadData({ silentErrorToast: true })
      if (useAccountsSummaryState().value.summary) {
        void statsApi.refreshAccountsSummary()
      }
      const stopped = localStopRequested.value && processed < normalizedAccounts.length
      updateLocalProgress({ total: normalizedAccounts.length, processed, done: true })
      if (stopped) {
        toast.warning(`${title}已停止：已处理 ${processed}/${normalizedAccounts.length} 个`)
      } else if (errors.length > 0) {
        toast.warning(`${title}完成：新增 ${addedCount}，跳过 ${skippedCount}，刷新 ${refreshedCount}，失败 ${errors.length}`)
      } else {
        toast.success(`${title}完成：新增 ${addedCount}，跳过 ${skippedCount}，刷新 ${refreshedCount}`)
      }
      if (addedCount + skippedCount + refreshedCount > 0) {
        manualTokenText.value = ''
        sessionJsonText.value = ''
      }
    } catch (error) {
      updateLocalProgress({ total: normalizedAccounts.length, processed, done: true, error: normalizeErrorMessage(error) })
      setError(`${title}失败`, error)
    } finally {
      importBusy.value = false
    }
  }

  async function importTokenBatch(tokens: string[], sourceType: 'web' | 'codex', title: string) {
    const records: StructuredChatGPTAccountImport[] = uniqueTokens(tokens).map((accessToken) => ({
      access_token: accessToken,
    }))
    await importStructuredChatGPTBatch(records, sourceType, title)
  }

  /**
   * Vivify / igly 凭据批量导入：一行一个 Session Token 或 Cookie，
   * 严格保持 source_type = 'vivify' 或 'igly'，绝不错误改写到其他渠道。
   */
  async function importCookieChannelBatch(
    lines: string[],
    channel: 'vivify' | 'igly',
    title: string,
  ) {
    const normalizedLines = uniqueTokens(lines)
    const channelLabel = channel === 'igly' ? 'igly' : 'Vivify'
    if (!normalizedLines.length) {
      toast.warning(`没有可导入的 ${channelLabel} 凭据`)
      return
    }

    const confirmed = await confirmDialog.ask({
      title,
      message: `即将导入 ${normalizedLines.length} 个 ${channelLabel} 账号（source_type=${channel}）。已存在相同凭据的账号会自动跳过。是否继续？`,
      confirmText: '确认导入',
      cancelText: '取消',
    })
    if (!confirmed) return

    importBusy.value = true
    openLocalProgress(title, normalizedLines.length)
    let addedCount = 0
    let skippedCount = 0
    let refreshedCount = 0
    let processed = 0
    const errors: string[] = []
    try {
      for (let index = 0; index < normalizedLines.length; index += IMPORT_BATCH_SIZE) {
        if (localStopRequested.value) break
        const batch = normalizedLines.slice(index, index + IMPORT_BATCH_SIZE)
        try {
          const result = await accountsApi.importAccounts(
            batch.map((line) => ({
              ...classifyCookieOrSessionCredential(line, credentialFieldMode.value),
              channel_id: channel,
              type: channel,
              source_type: channel,
            })),
            channel,
            { refresh: false, returnItems: false },
          )
          addedCount += Number(result.added || 0)
          skippedCount += Number(result.skipped || 0)
          refreshedCount += Number(result.refreshed || 0)
          errors.push(...(Array.isArray(result.errors) ? result.errors.filter(Boolean) : []))
        } catch (error) {
          errors.push(`${batch[0]?.slice(0, 10) || '-'}... 等 ${batch.length} 个：${normalizeErrorMessage(error)}`)
        } finally {
          processed = Math.min(normalizedLines.length, processed + batch.length)
          updateLocalProgress({ total: normalizedLines.length, processed, done: processed >= normalizedLines.length })
        }
      }

      await loadData({ silentErrorToast: true })
      if (useAccountsSummaryState().value.summary) {
        void statsApi.refreshAccountsSummary()
      }
      const stopped = localStopRequested.value && processed < normalizedLines.length
      updateLocalProgress({ total: normalizedLines.length, processed, done: true })
      if (stopped) {
        toast.warning(`${title}已停止：已处理 ${processed}/${normalizedLines.length} 个`)
      } else if (errors.length > 0) {
        toast.warning(`${title}完成：新增 ${addedCount}，跳过 ${skippedCount}，失败 ${errors.length}`)
      } else {
        toast.success(`${title}完成：新增 ${addedCount}，跳过 ${skippedCount}`)
      }
      if (addedCount + skippedCount + refreshedCount > 0) {
        if (channel === 'vivify') vivifyCredentialText.value = ''
        else iglyCredentialText.value = ''
      }
    } catch (error) {
      updateLocalProgress({ total: normalizedLines.length, processed, done: true, error: normalizeErrorMessage(error) })
      setError(`${title}失败`, error)
    } finally {
      importBusy.value = false
    }
  }

  async function importManualTokenText() {
    await importTokenBatch(parseTokenLines(manualTokenText.value), chatgptImportLine.value, '导入 Access Token')
  }

  async function importTokenTextFile(file: File | null | undefined) {
    if (!file) return
    const text = await file.text()
    manualTokenText.value = text
    await importManualTokenText()
  }

  async function importSessionJson() {
    try {
      const accounts = parseSessionJsonAccounts(sessionJsonText.value)
      await importStructuredChatGPTBatch(accounts, chatgptImportLine.value, '导入 Session JSON')
    } catch (error) {
      setError('解析 Session JSON 失败', error)
    }
  }

  async function importLocalCPAFiles(files: FileList | File[] | null | undefined) {
    const fileList = Array.from(files || [])
    if (!fileList.length) return
    importBusy.value = true
    try {
      const accounts: StructuredChatGPTAccountImport[] = []
      for (const file of fileList) {
        const text = await file.text()
        accounts.push(...parseCPAJsonAccounts(text, file.name))
      }
      importBusy.value = false
      await importStructuredChatGPTBatch(accounts, chatgptImportLine.value, '导入 CPA JSON 文件')
    } catch (error) {
      setError('导入 CPA JSON 文件失败', error)
    } finally {
      importBusy.value = false
    }
  }

  async function importVivifyCredentialText() {
    await importCookieChannelBatch(parseTokenLines(vivifyCredentialText.value), 'vivify', '导入 Vivify 凭据')
  }

  async function importVivifyCredentialFile(file: File | null | undefined) {
    if (!file) return
    const text = await file.text()
    vivifyCredentialText.value = text
    await importVivifyCredentialText()
  }

  async function importIglyCredentialText() {
    await importCookieChannelBatch(parseTokenLines(iglyCredentialText.value), 'igly', '导入 igly 凭据')
  }

  async function importIglyCredentialFile(file: File | null | undefined) {
    if (!file) return
    const text = await file.text()
    iglyCredentialText.value = text
    await importIglyCredentialText()
  }

  return {
    importBusy,
    showImportModal,
    importMode,
    importModeOptions,
    importModeSections,
    chatgptImportLine,
    chatgptLineOptions,
    credentialFieldMode,
    credentialFieldModeOptions,
    manualTokenText,
    sessionJsonText,
    vivifyCredentialText,
    iglyCredentialText,
    setImportMode,
    openImportModal,
    closeImportModal,
    importManualTokenText,
    importTokenTextFile,
    importSessionJson,
    importLocalCPAFiles,
    importVivifyCredentialText,
    importVivifyCredentialFile,
    importIglyCredentialText,
    importIglyCredentialFile,
  }
}

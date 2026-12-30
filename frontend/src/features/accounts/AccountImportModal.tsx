import { useRef, useState } from 'react'
import { AlertTriangle, FileUp, Upload } from 'lucide-react'
import type { AccountCreateItemInput } from '@/contracts/console'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  parseAccessTokenLines,
  parseCookieChannelLines,
  parseCpaJsonFiles,
  parseSessionJsonInput,
  type AccountImportMode,
  type ChatGPTImportLine,
  type CookieCredentialFieldMode,
  type LocalFilePayload,
  type ParsedImportPreview,
} from './accountImportParsers'

export interface ImportStartPayload {
  mode: AccountImportMode
  title: string
  scopeLabel: string
  refresh: boolean
  items: AccountCreateItemInput[]
}

export interface AccountImportModalProps {
  open: boolean
  busy: boolean
  onOpenChange: (open: boolean) => void
  onStartBatchImport: (payload: ImportStartPayload) => void
}

const IMPORT_MODE_TABS: ReadonlyArray<{
  value: AccountImportMode
  group: string
  label: string
}> = [
  { value: 'access_token', group: 'ChatGPT', label: 'Access Token' },
  { value: 'session_json', group: 'ChatGPT', label: 'Session JSON' },
  { value: 'cpa_json', group: 'ChatGPT', label: 'CPA JSON 文件' },
  { value: 'vivify_credential', group: 'Vivify', label: 'Vivify 凭据' },
  { value: 'igly_credential', group: 'igly', label: 'igly 凭据' },
]

function readFileAsText(file: File): Promise<string> {
  if (typeof file.text === 'function') {
    return file.text()
  }
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(String(reader.result ?? ''))
    reader.onerror = () => reject(new Error('读取本地文件失败'))
    reader.readAsText(file)
  })
}

function AccountImportModalBody({
  busy,
  onClose,
  onStartBatchImport,
}: {
  busy: boolean
  onClose: () => void
  onStartBatchImport: (payload: ImportStartPayload) => void
}) {
  const [mode, setMode] = useState<AccountImportMode>('access_token')
  const [chatgptLine, setChatgptLine] = useState<ChatGPTImportLine>('web')

  // 五种模式完全隔离状态（尤其 Vivify 与 igly 独立输入框与独立字段模式，切换绝不串数据）
  const [accessTokenText, setAccessTokenText] = useState('')
  const [sessionJsonText, setSessionJsonText] = useState('')
  const [cpaFiles, setCpaFiles] = useState<LocalFilePayload[]>([])
  const [vivifyText, setVivifyText] = useState('')
  const [vivifyFieldMode, setVivifyFieldMode] =
    useState<CookieCredentialFieldMode>('auto')
  const [iglyText, setIglyText] = useState('')
  const [iglyFieldMode, setIglyFieldMode] =
    useState<CookieCredentialFieldMode>('auto')

  const [parseError, setParseError] = useState<string | null>(null)
  const [preview, setPreview] = useState<ParsedImportPreview | null>(null)
  const [confirmOpen, setConfirmOpen] = useState(false)

  const txtFileInputRef = useRef<HTMLInputElement | null>(null)
  const cpaFileInputRef = useRef<HTMLInputElement | null>(null)

  const handleModeChange = (nextMode: AccountImportMode) => {
    setMode(nextMode)
    setParseError(null)
    setPreview(null)
  }

  const runLocalParse = (): ParsedImportPreview | null => {
    setParseError(null)
    let outcome
    if (mode === 'access_token') {
      outcome = parseAccessTokenLines(accessTokenText, chatgptLine)
    } else if (mode === 'session_json') {
      outcome = parseSessionJsonInput(sessionJsonText, chatgptLine)
    } else if (mode === 'cpa_json') {
      outcome = parseCpaJsonFiles(cpaFiles, chatgptLine)
    } else if (mode === 'vivify_credential') {
      outcome = parseCookieChannelLines(vivifyText, 'vivify', vivifyFieldMode)
    } else {
      outcome = parseCookieChannelLines(iglyText, 'igly', iglyFieldMode)
    }

    if (!outcome.ok) {
      setPreview(null)
      setParseError(outcome.error)
      return null
    }
    setPreview(outcome.preview)
    return outcome.preview
  }

  const handleTxtFileChange = async (
    event: React.ChangeEvent<HTMLInputElement>,
  ) => {
    const file = event.target.files?.[0]
    event.target.value = ''
    if (!file) return
    try {
      const content = await readFileAsText(file)
      if (mode === 'access_token') {
        setAccessTokenText(content)
      } else if (mode === 'vivify_credential') {
        setVivifyText(content)
      } else if (mode === 'igly_credential') {
        setIglyText(content)
      }
      setParseError(null)
      setPreview(null)
    } catch {
      setParseError('读取本地文本文件失败，请确认文件可读且为 UTF-8 编码。')
    }
  }

  const handleCpaFilesChange = async (
    event: React.ChangeEvent<HTMLInputElement>,
  ) => {
    const selected = Array.from(event.target.files ?? [])
    event.target.value = ''
    if (selected.length === 0) return

    setParseError(null)
    setPreview(null)
    try {
      const loaded: LocalFilePayload[] = []
      for (const file of selected) {
        const text = await readFileAsText(file)
        loaded.push({ name: file.name, text })
      }
      setCpaFiles(loaded)
      // 选定多文件后立即做本地整批校验（任一空文件/坏 JSON/无有效条目立即整次报错，不提前上传）
      const outcome = parseCpaJsonFiles(loaded, chatgptLine)
      if (!outcome.ok) {
        setParseError(outcome.error)
        setPreview(null)
      } else {
        setPreview(outcome.preview)
      }
    } catch {
      setParseError('读取选中的 JSON 文件失败，已中止解析。')
      setPreview(null)
    }
  }

  const handleOpenConfirm = () => {
    const parsed = runLocalParse()
    if (!parsed || parsed.items.length === 0) {
      return
    }
    setConfirmOpen(true)
  }

  const targetSummaryLabel = (() => {
    if (mode === 'vivify_credential') return 'Vivify（source_type=vivify）'
    if (mode === 'igly_credential') return 'igly（source_type=igly）'
    return chatgptLine === 'codex'
      ? 'ChatGPT · Codex 线路（source_type=codex）'
      : 'ChatGPT · Web 线路（source_type=web）'
  })()

  const importTitle = (() => {
    switch (mode) {
      case 'access_token':
        return '批量导入 Access Token'
      case 'session_json':
        return '批量导入 Session JSON'
      case 'cpa_json':
        return '批量导入 CPA JSON 文件'
      case 'vivify_credential':
        return '批量导入 Vivify 凭据'
      case 'igly_credential':
        return '批量导入 igly 凭据'
    }
  })()

  const handleConfirmImport = () => {
    if (!preview || preview.items.length === 0) return
    const itemsCopy = [...preview.items]
    const isChatGPT =
      mode === 'access_token' || mode === 'session_json' || mode === 'cpa_json'
    setConfirmOpen(false)
    onClose()
    onStartBatchImport({
      mode,
      title: importTitle,
      scopeLabel: targetSummaryLabel,
      refresh: isChatGPT,
      items: itemsCopy,
    })
  }

  const isChatGPTMode =
    mode === 'access_token' || mode === 'session_json' || mode === 'cpa_json'
  const batchCount = preview ? Math.ceil(preview.items.length / 20) : 0

  return (
    <>
      <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
        <DialogTitle>批量导入账号</DialogTitle>
        <DialogDescription className="mt-1">
          全部在浏览器本地完成解析与去重预览，确认后按每批 20 条串行提交；错误仅报文件/行位置与受控原因，绝不回显凭据原文。
        </DialogDescription>
      </div>

      <div className="console-scroll flex-1 space-y-4 overflow-y-auto px-5 py-4">
        {/* 五种导入模式切换 */}
        <div
          role="tablist"
          aria-label="选择批量导入模式"
          className="flex flex-wrap gap-1.5"
        >
          {IMPORT_MODE_TABS.map((tab) => {
            const active = tab.value === mode
            return (
              <button
                key={tab.value}
                type="button"
                role="tab"
                aria-selected={active}
                disabled={busy}
                onClick={() => handleModeChange(tab.value)}
                className={`inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-[12px] font-medium transition-colors cursor-pointer ${
                  active
                    ? 'border-[var(--primary)] bg-[var(--primary-soft)] text-[var(--primary-text)]'
                    : 'border-[var(--border)] bg-[var(--canvas)] text-[var(--muted-foreground)] hover:text-[var(--foreground)]'
                }`}
              >
                <span className="text-[10.5px] opacity-75">{tab.group}</span>
                <span>{tab.label}</span>
              </button>
            )
          })}
        </div>

        {/* ChatGPT Web / Codex 目标线路 */}
        {isChatGPTMode && (
          <div className="space-y-1">
            <label
              htmlFor="import-chatgpt-line"
              className="block text-[12px] font-medium text-[var(--muted-foreground)]"
            >
              ChatGPT 目标执行线路
            </label>
            <Select
              value={chatgptLine}
              onValueChange={(value) => {
                setChatgptLine(value as ChatGPTImportLine)
                setPreview(null)
              }}
            >
              <SelectTrigger
                id="import-chatgpt-line"
                aria-label="导入 ChatGPT 目标线路"
                className="w-full"
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="web">
                  ChatGPT · Web 线路（source_type=web，默认 free）
                </SelectItem>
                <SelectItem value="codex">
                  ChatGPT · Codex 线路（source_type=codex，默认 plus）
                </SelectItem>
              </SelectContent>
            </Select>
          </div>
        )}

        {/* 模式 1：Access Token */}
        {mode === 'access_token' && (
          <div className="space-y-2">
            <div className="flex items-center justify-between gap-2">
              <label
                htmlFor="import-access-token-text"
                className="text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                粘贴多行 Access Token（忽略空行与 # 注释行，自动去重）
              </label>
              <Button
                variant="outline"
                size="sm"
                onClick={() => txtFileInputRef.current?.click()}
              >
                <FileUp className="size-3.5" aria-hidden="true" />
                <span>读取 .txt 文件</span>
              </Button>
            </div>
            <textarea
              id="import-access-token-text"
              rows={6}
              value={accessTokenText}
              spellCheck={false}
              placeholder="每行一个 Access Token，# 开头行为注释"
              onChange={(event) => {
                setAccessTokenText(event.target.value)
                setPreview(null)
                setParseError(null)
              }}
              className="console-scroll w-full rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2 font-mono-tech text-[12px] text-[var(--foreground)] placeholder:text-[var(--subtle-foreground)] focus-visible:outline-2 focus-visible:outline-[var(--focus-ring)]"
            />
          </div>
        )}

        {/* 模式 2：Session JSON */}
        {mode === 'session_json' && (
          <div className="space-y-2">
            <label
              htmlFor="import-session-json-text"
              className="block text-[12px] font-medium text-[var(--muted-foreground)]"
            >
              粘贴 Session JSON（支持单对象、数组或 accounts / items / data / results 容器）
            </label>
            <textarea
              id="import-session-json-text"
              rows={7}
              value={sessionJsonText}
              spellCheck={false}
              placeholder='例如：[{"access_token": "...", "refresh_token": "..."}]'
              onChange={(event) => {
                setSessionJsonText(event.target.value)
                setPreview(null)
                setParseError(null)
              }}
              className="console-scroll w-full rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2 font-mono-tech text-[12px] text-[var(--foreground)] placeholder:text-[var(--subtle-foreground)] focus-visible:outline-2 focus-visible:outline-[var(--focus-ring)]"
            />
          </div>
        )}

        {/* 模式 3：CPA JSON 多文件 */}
        {mode === 'cpa_json' && (
          <div className="space-y-2.5 rounded-xl border border-[var(--border)] bg-[var(--canvas)] p-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <div className="text-[13px] font-medium text-[var(--foreground)]">
                  选择本地 CPA JSON 文件（支持多选）
                </div>
                <p className="mt-0.5 text-[11.5px] text-[var(--muted-foreground)]">
                  逐文件本地解析并合并去重；若任一文件为空、语法无效或无有效条目，整次解析立即停止。
                </p>
              </div>
              <Button
                variant="outline"
                size="sm"
                onClick={() => cpaFileInputRef.current?.click()}
              >
                <FileUp className="size-3.5" aria-hidden="true" />
                <span>选择 .json 文件</span>
              </Button>
            </div>
            <input
              ref={cpaFileInputRef}
              type="file"
              accept=".json,application/json"
              multiple
              aria-label="选择 CPA JSON 文件"
              className="hidden"
              onChange={(event) => void handleCpaFilesChange(event)}
            />
            {cpaFiles.length > 0 && (
              <ul className="space-y-1 rounded-lg border border-[var(--border)] bg-[var(--card)] px-3 py-2 text-[12px] text-[var(--muted-foreground)]">
                {cpaFiles.map((f, idx) => (
                  <li key={`${f.name}-${idx}`} className="truncate">
                    #{idx + 1} · {f.name}
                  </li>
                ))}
              </ul>
            )}
          </div>
        )}

        {/* 模式 4：Vivify 独立输入 */}
        {mode === 'vivify_credential' && (
          <div className="space-y-3">
            <div className="space-y-1">
              <label
                htmlFor="import-vivify-field-mode"
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                Vivify 凭据字段识别方式（严格固定 Vivify 渠道）
              </label>
              <Select
                value={vivifyFieldMode}
                onValueChange={(value) => {
                  setVivifyFieldMode(value as CookieCredentialFieldMode)
                  setPreview(null)
                }}
              >
                <SelectTrigger
                  id="import-vivify-field-mode"
                  aria-label="Vivify 凭据字段识别方式"
                  className="w-full"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="auto">
                    自动识别（含分号或 k=v 为 Cookie，否则为 Session Token）
                  </SelectItem>
                  <SelectItem value="session_token">
                    强制按 Session Token 导入
                  </SelectItem>
                  <SelectItem value="cookie">强制按完整 Cookie 导入</SelectItem>
                </SelectContent>
              </Select>
            </div>

            <div className="flex items-center justify-between gap-2">
              <label
                htmlFor="import-vivify-text"
                className="text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                粘贴多行 Vivify 凭据
              </label>
              <Button
                variant="outline"
                size="sm"
                onClick={() => txtFileInputRef.current?.click()}
              >
                <FileUp className="size-3.5" aria-hidden="true" />
                <span>读取 .txt 文件</span>
              </Button>
            </div>
            <textarea
              id="import-vivify-text"
              rows={6}
              value={vivifyText}
              spellCheck={false}
              placeholder="每行一条 Vivify Session Token 或完整 Cookie，# 开头行为注释"
              onChange={(event) => {
                setVivifyText(event.target.value)
                setPreview(null)
                setParseError(null)
              }}
              className="console-scroll w-full rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2 font-mono-tech text-[12px] text-[var(--foreground)] placeholder:text-[var(--subtle-foreground)] focus-visible:outline-2 focus-visible:outline-[var(--focus-ring)]"
            />
          </div>
        )}

        {/* 模式 5：igly 独立输入（与 Vivify 完全隔离） */}
        {mode === 'igly_credential' && (
          <div className="space-y-3">
            <div className="space-y-1">
              <label
                htmlFor="import-igly-field-mode"
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                igly 凭据字段识别方式（严格固定 igly 渠道）
              </label>
              <Select
                value={iglyFieldMode}
                onValueChange={(value) => {
                  setIglyFieldMode(value as CookieCredentialFieldMode)
                  setPreview(null)
                }}
              >
                <SelectTrigger
                  id="import-igly-field-mode"
                  aria-label="igly 凭据字段识别方式"
                  className="w-full"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="auto">
                    自动识别（含分号或 k=v 为 Cookie，否则为 Session Token）
                  </SelectItem>
                  <SelectItem value="session_token">
                    强制按 Session Token 导入
                  </SelectItem>
                  <SelectItem value="cookie">强制按完整 Cookie 导入</SelectItem>
                </SelectContent>
              </Select>
            </div>

            <div className="flex items-center justify-between gap-2">
              <label
                htmlFor="import-igly-text"
                className="text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                粘贴多行 igly 凭据
              </label>
              <Button
                variant="outline"
                size="sm"
                onClick={() => txtFileInputRef.current?.click()}
              >
                <FileUp className="size-3.5" aria-hidden="true" />
                <span>读取 .txt 文件</span>
              </Button>
            </div>
            <textarea
              id="import-igly-text"
              rows={6}
              value={iglyText}
              spellCheck={false}
              placeholder="每行一条 igly Session Token 或完整 Cookie，# 开头行为注释"
              onChange={(event) => {
                setIglyText(event.target.value)
                setPreview(null)
                setParseError(null)
              }}
              className="console-scroll w-full rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2 font-mono-tech text-[12px] text-[var(--foreground)] placeholder:text-[var(--subtle-foreground)] focus-visible:outline-2 focus-visible:outline-[var(--focus-ring)]"
            />
          </div>
        )}

        {/* 共享单 .txt 文件选择器（仅按当前 mode 填充各自独立 state） */}
        <input
          ref={txtFileInputRef}
          type="file"
          accept=".txt,text/plain"
          aria-label="选择文本凭据文件"
          className="hidden"
          onChange={(event) => void handleTxtFileChange(event)}
        />

        {/* 本地解析错误提示（绝不回显凭据原文） */}
        {parseError && (
          <div
            role="alert"
            className="flex items-start gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2.5 text-[12px] text-[var(--foreground)]"
          >
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
            <span>{parseError}</span>
          </div>
        )}

        {/* 本地解析预览卡片 */}
        {preview && (
          <div
            role="status"
            aria-label="本地导入预览结果"
            className="space-y-1.5 rounded-xl border border-[var(--primary-soft-border)] bg-[var(--primary-soft)]/40 px-3.5 py-2.5 text-[12px] text-[var(--foreground)]"
          >
            <div className="font-semibold text-[var(--primary-text)]">
              本地解析就绪：共 {preview.items.length} 条待导入账号（将分 {batchCount} 批，每批 20 条串行提交）
            </div>
            <div className="flex flex-wrap gap-x-3 gap-y-1 text-[var(--muted-foreground)] num-tabular">
              <span>原始候选：{preview.totalRawCandidates} 条</span>
              <span>已去重：{preview.dedupedCount} 条</span>
              {preview.withRefreshCount > 0 && (
                <span>含 Refresh Token：{preview.withRefreshCount} 条</span>
              )}
              {preview.sessionCount > 0 && (
                <span>Session Token：{preview.sessionCount} 条</span>
              )}
              {preview.cookieCount > 0 && (
                <span>Cookie：{preview.cookieCount} 条</span>
              )}
            </div>
          </div>
        )}
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border)] px-5 py-3">
        <Button
          variant="outline"
          size="sm"
          disabled={busy}
          onClick={() => {
            runLocalParse()
          }}
        >
          本地解析预览
        </Button>

        <div className="flex items-center gap-2">
          <Button variant="ghost" size="sm" disabled={busy} onClick={onClose}>
            取消
          </Button>
          <Button
            variant="primary"
            size="sm"
            disabled={busy}
            onClick={handleOpenConfirm}
          >
            <Upload className="size-3.5" aria-hidden="true" />
            <span>下一步确认导入</span>
          </Button>
        </div>
      </div>

      <ConfirmActionDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={`确认${importTitle}`}
        description="确认后将按每批 20 条串行写入；中途停止不会撤销已提交批次。"
        summaryItems={
          preview
            ? [
                { label: '目标渠道 / 线路', value: targetSummaryLabel },
                { label: '待提交账号数', value: `${preview.items.length} 条` },
                { label: '计划串行批次数', value: `${batchCount} 批（每批 20 条）` },
                ...(preview.dedupedCount > 0
                  ? [
                      {
                        label: '本地已去重',
                        value: `${preview.dedupedCount} 条`,
                      },
                    ]
                  : []),
              ]
            : []
        }
        confirmLabel="确认开始导入"
        onConfirm={handleConfirmImport}
      />
    </>
  )
}

export function AccountImportModal({
  open,
  busy,
  onOpenChange,
  onStartBatchImport,
}: AccountImportModalProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        side="center"
        className="flex max-h-[88dvh] w-[min(640px,calc(100vw-24px))] flex-col p-0"
      >
        {open ? (
          <AccountImportModalBody
            busy={busy}
            onClose={() => onOpenChange(false)}
            onStartBatchImport={onStartBatchImport}
          />
        ) : null}
      </DialogContent>
    </Dialog>
  )
}

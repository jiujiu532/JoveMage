import { useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  CheckCircle2,
  Loader2,
  PlugZap,
  XCircle,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  ImageStorageWebdavNodeConfig,
  WebdavNodeTestResult,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { useConsoleServices } from '@/contracts/context'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { sanitizeSyncError } from '@/lib/mediaReplica'
import {
  DEFAULT_WEBDAV_ROOT_PATH,
  extractHttpUrlOrigin,
  isBlankOrSentinelPassword,
  normalizeWebdavNodeUrl,
  normalizeWebdavRootPath,
  validateWebdavNodeId,
  validateWebdavNodeUrl,
  validateWebdavRootPath,
} from '@/lib/storageValidation'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import {
  classifyStorageError,
  clearAllPasswordInputsInDom,
  generateStableWebdavNodeId,
  type ImageStorageNodeDraft,
} from './storageHelpers'

export interface WebdavNodeEditorDialogProps {
  open: boolean
  mode: 'create' | 'edit'
  initialNode: ImageStorageNodeDraft | null
  savedBaselineNode?: ImageStorageWebdavNodeConfig
  existingNodes: readonly ImageStorageNodeDraft[]
  onOpenChange: (open: boolean) => void
  onSubmit: (
    node: ImageStorageNodeDraft,
    testResult: WebdavNodeTestResult | null,
  ) => void
}

interface NodeEditorBodyProps {
  mode: 'create' | 'edit'
  initialNode: ImageStorageNodeDraft | null
  savedBaselineNode?: ImageStorageWebdavNodeConfig
  existingNodes: readonly ImageStorageNodeDraft[]
  onClose: () => void
  onSubmit: (
    node: ImageStorageNodeDraft,
    testResult: WebdavNodeTestResult | null,
  ) => void
}

function NodeEditorDialogBody({
  mode,
  initialNode,
  savedBaselineNode,
  existingNodes,
  onClose,
  onSubmit,
}: NodeEditorBodyProps) {
  const { dataSource } = useConsoleServices()
  const [id, setId] = useState(() =>
    mode === 'edit' && initialNode
      ? initialNode.id
      : generateStableWebdavNodeId(existingNodes),
  )
  const [name, setName] = useState(() =>
    mode === 'edit' && initialNode ? initialNode.name : '',
  )
  const [url, setUrl] = useState(() =>
    mode === 'edit' && initialNode ? initialNode.url : '',
  )
  const [rootPath, setRootPath] = useState(() =>
    mode === 'edit' && initialNode
      ? initialNode.rootPath || DEFAULT_WEBDAV_ROOT_PATH
      : DEFAULT_WEBDAV_ROOT_PATH,
  )
  const [username, setUsername] = useState(() =>
    mode === 'edit' && initialNode ? initialNode.username : '',
  )
  // 密码框默认留空，绝不回填 ******** 或 [REDACTED]
  const [password, setPassword] = useState(() =>
    mode === 'edit' &&
    initialNode &&
    !isBlankOrSentinelPassword(initialNode.password)
      ? initialNode.password
      : '',
  )
  const [enabled, setEnabled] = useState(() =>
    mode === 'edit' && initialNode ? initialNode.enabled : true,
  )

  const [validationError, setValidationError] = useState('')
  const [testing, setTesting] = useState(false)
  const [testResult, setTestResult] = useState<WebdavNodeTestResult | null>(
    null,
  )

  const passwordInputRef = useRef<HTMLInputElement | null>(null)
  const testAbortRef = useRef<AbortController | null>(null)
  const mountedRef = useRef(true)

  const hasSavedPassword =
    mode === 'edit' &&
    Boolean(savedBaselineNode?.hasPassword || initialNode?.hasPassword)
  const savedOrigin = useMemo(
    () =>
      savedBaselineNode
        ? extractHttpUrlOrigin(savedBaselineNode.url)
        : initialNode
          ? extractHttpUrlOrigin(initialNode.url)
          : '',
    [initialNode, savedBaselineNode],
  )
  const savedUsername = (
    savedBaselineNode?.username ??
    initialNode?.username ??
    ''
  ).trim()

  const requiresCrossOriginPassword = useMemo(() => {
    if (mode !== 'edit' || !hasSavedPassword) return false
    if (!isBlankOrSentinelPassword(password)) return false
    if (!savedOrigin) return false
    const currentOrigin = extractHttpUrlOrigin(url)
    return Boolean(currentOrigin && currentOrigin !== savedOrigin)
  }, [hasSavedPassword, mode, password, savedOrigin, url])

  const usernameChangedWithSavedPassword = useMemo(() => {
    if (mode !== 'edit' || !hasSavedPassword) return false
    if (!isBlankOrSentinelPassword(password)) return false
    if (requiresCrossOriginPassword) return false
    return username.trim() !== savedUsername
  }, [
    hasSavedPassword,
    mode,
    password,
    requiresCrossOriginPassword,
    savedUsername,
    username,
  ])

  const rootPathInstantError = useMemo(
    () => validateWebdavRootPath(rootPath),
    [rootPath],
  )

  // pagehide / 强制旁路 / 卸载立即清零密码明文与中止测试请求
  useEffect(() => {
    mountedRef.current = true
    const pwdInputEl = passwordInputRef.current
    const clearSecret = () => {
      testAbortRef.current?.abort()
      testAbortRef.current = null
      if (passwordInputRef.current) {
        passwordInputRef.current.value = ''
      } else if (pwdInputEl) {
        pwdInputEl.value = ''
      }
      clearAllPasswordInputsInDom()
      if (mountedRef.current) {
        setPassword('')
      }
    }
    const unsubBypass = onForcedNavigationBypass(clearSecret)
    if (typeof window !== 'undefined') {
      window.addEventListener('pagehide', clearSecret)
    }
    return () => {
      mountedRef.current = false
      unsubBypass()
      testAbortRef.current?.abort()
      testAbortRef.current = null
      // 卸载时显式清零密码输入框 DOM 原值，防止内存/BFCache 残留
      if (pwdInputEl) {
        pwdInputEl.value = ''
      }
      if (typeof window !== 'undefined') {
        window.removeEventListener('pagehide', clearSecret)
      }
    }
  }, [])

  const isSentinelPasswordInput = (raw: string): boolean => {
    const trimmed = raw.trim()
    return trimmed.length > 0 && isBlankOrSentinelPassword(trimmed)
  }

  const validateConnectionFields = (): string => {
    const urlErr = validateWebdavNodeUrl(url)
    if (urlErr) return urlErr
    const rootErr = validateWebdavRootPath(rootPath)
    if (rootErr) return rootErr
    if (isSentinelPasswordInput(password)) {
      return '请勿输入占位符（如 ******** 或 [REDACTED]）作为 WebDAV 密码；如需沿用已保存密码请直接留空。'
    }
    if (requiresCrossOriginPassword) {
      return '跨源变更 WebDAV 服务地址后必须重新输入明文密码（禁止跨源借用已保存凭据）。'
    }
    return ''
  }

  const validateFullDraft = (): string => {
    const cleanId = id.trim()
    const idErr = validateWebdavNodeId(cleanId)
    if (idErr) return idErr
    if (mode === 'create') {
      const duplicate = existingNodes.some(
        (n) => n.id.toLowerCase() === cleanId.toLowerCase(),
      )
      if (duplicate) {
        return `节点 ID「${cleanId}」已存在，请使用其他稳定标识。`
      }
    }
    return validateConnectionFields()
  }

  const handleTest = async () => {
    if (testing || typeof dataSource.testWebdavNode !== 'function') return
    setValidationError('')
    const err = validateConnectionFields()
    if (err) {
      setValidationError(err)
      return
    }
    testAbortRef.current?.abort()
    const controller = new AbortController()
    testAbortRef.current = controller
    setTesting(true)
    setTestResult(null)
    try {
      const res = await dataSource.testWebdavNode(
        {
          ...(mode === 'edit' && initialNode ? { nodeId: initialNode.id } : {}),
          url: normalizeWebdavNodeUrl(url),
          rootPath: normalizeWebdavRootPath(rootPath),
          username: username.trim(),
          ...(!isBlankOrSentinelPassword(password)
            ? { password: password.trim() }
            : {}),
        },
        controller.signal,
      )
      if (!mountedRef.current || controller.signal.aborted) return
      const safeRes: WebdavNodeTestResult = {
        ...res,
        message: sanitizeSyncError(res.message),
      }
      setTestResult(safeRes)
      if (safeRes.ok) {
        toast.success('WebDAV 连通性测试成功')
      } else {
        toast.error(safeRes.message || 'WebDAV 连通性测试失败')
      }
    } catch (caught) {
      if (isAbortError(caught) || !mountedRef.current) return
      const classified = classifyStorageError(caught, 'WebDAV 连接测试失败')
      setValidationError(classified.message)
      setTestResult({
        ok: false,
        statusCode: 0,
        rootExists: false,
        latencyMs: 0,
        message: classified.message,
      })
    } finally {
      if (testAbortRef.current === controller) {
        testAbortRef.current = null
      }
      if (mountedRef.current) {
        setTesting(false)
      }
    }
  }

  const handleSubmit = (event: React.FormEvent) => {
    event.preventDefault()
    const err = validateFullDraft()
    if (err) {
      setValidationError(err)
      return
    }
    const cleanId = id.trim()
    onSubmit(
      {
        id: cleanId,
        name: name.trim() || cleanId,
        url: normalizeWebdavNodeUrl(url),
        rootPath: normalizeWebdavRootPath(rootPath),
        username: username.trim(),
        password: isBlankOrSentinelPassword(password) ? '' : password.trim(),
        hasPassword: hasSavedPassword,
        enabled,
      },
      testResult,
    )
  }

  return (
    <form onSubmit={handleSubmit} className="flex min-h-0 flex-col">
      <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
        <DialogTitle className="text-[15px]">
          {mode === 'create' ? '新增 WebDAV 存储节点' : '编辑 WebDAV 存储节点'}
        </DialogTitle>
        <DialogDescription className="mt-1 text-[12.5px]">
          {mode === 'create'
            ? '为新节点分配稳定 ID 并填写 WebDAV 连接参数；连通测试不会修改默认节点或触发历史补传。'
            : '节点 ID 创建后不可修改；已保存密码绝不回显，留空将在同源前提下沿用原密码。'}
        </DialogDescription>
      </div>

      <div className="console-scroll flex-1 space-y-4 overflow-y-auto px-5 py-4">
        <div className="grid grid-cols-1 gap-3.5 sm:grid-cols-2">
          <div className="space-y-1.5">
            <label
              htmlFor="webdav-node-id"
              className="block text-[12.5px] font-medium text-[var(--foreground)]"
            >
              节点 ID（稳定标识）
            </label>
            <Input
              id="webdav-node-id"
              value={id}
              onChange={(e) => {
                setId(e.target.value)
                setValidationError('')
              }}
              disabled={mode === 'edit' || testing}
              placeholder="例如：webdav-main"
              className="font-mono-tech"
            />
          </div>

          <div className="space-y-1.5">
            <label
              htmlFor="webdav-node-name"
              className="block text-[12.5px] font-medium text-[var(--foreground)]"
            >
              节点名称
            </label>
            <Input
              id="webdav-node-name"
              value={name}
              onChange={(e) => {
                setName(e.target.value)
                setValidationError('')
              }}
              disabled={testing}
              placeholder="例如：主网盘 / NAS WebDAV"
            />
          </div>
        </div>

        <div className="space-y-1.5">
          <label
            htmlFor="webdav-node-url"
            className="block text-[12.5px] font-medium text-[var(--foreground)]"
          >
            WebDAV 服务地址（URL）
          </label>
          <Input
            id="webdav-node-url"
            value={url}
            onChange={(e) => {
              setUrl(e.target.value)
              setValidationError('')
              setTestResult(null)
            }}
            disabled={testing}
            placeholder="https://dav.example.com/dav"
            className="font-mono-tech"
          />
          {mode === 'edit' && (
            <p className="text-[11.5px] text-[var(--muted-foreground)]">
              若该节点已有历史图片或同步任务引用，变更地址或根目录时保存将被后端拒绝（409
              node_in_use），请通过「新增节点」迁移新图写入。
            </p>
          )}
        </div>

        <div className="space-y-1.5">
          <label
            htmlFor="webdav-node-root-path"
            className="block text-[12.5px] font-medium text-[var(--foreground)]"
          >
            存储根目录（Root Path）
          </label>
          <Input
            id="webdav-node-root-path"
            value={rootPath}
            onChange={(e) => {
              setRootPath(e.target.value)
              setValidationError('')
              setTestResult(null)
            }}
            disabled={testing}
            placeholder={DEFAULT_WEBDAV_ROOT_PATH}
            className="font-mono-tech"
          />
          {rootPathInstantError && (
            <p className="text-[11.5px] font-medium text-[var(--status-abnormal)]">
              {rootPathInstantError}
            </p>
          )}
        </div>

        <div className="grid grid-cols-1 gap-3.5 sm:grid-cols-2">
          <div className="space-y-1.5">
            <label
              htmlFor="webdav-node-username"
              className="block text-[12.5px] font-medium text-[var(--foreground)]"
            >
              用户名
            </label>
            <Input
              id="webdav-node-username"
              value={username}
              onChange={(e) => {
                setUsername(e.target.value)
                setValidationError('')
                setTestResult(null)
              }}
              disabled={testing}
              autoComplete="off"
              placeholder="WebDAV 用户名"
            />
          </div>

          <div className="space-y-1.5">
            <div className="flex items-center justify-between gap-2">
              <label
                htmlFor="webdav-node-password"
                className="block text-[12.5px] font-medium text-[var(--foreground)]"
              >
                密码
              </label>
              {hasSavedPassword && (
                <Badge variant="normal" className="text-[10.5px]">
                  已保存密码
                </Badge>
              )}
            </div>
            <Input
              ref={passwordInputRef}
              id="webdav-node-password"
              type="password"
              data-storage-secret="true"
              value={password}
              onChange={(e) => {
                setPassword(e.target.value)
                setValidationError('')
                setTestResult(null)
              }}
              disabled={testing}
              autoComplete="new-password"
              placeholder={
                hasSavedPassword
                  ? '留空沿用已保存密码（绝不回显原值）'
                  : '请输入 WebDAV 密码'
              }
            />
            {requiresCrossOriginPassword ? (
              <p
                role="alert"
                className="text-[11.5px] font-medium text-[var(--status-limited)]"
              >
                检测到跨源变更 WebDAV 地址，必须输入明文新密码（禁止跨源借用原密码）。
              </p>
            ) : usernameChangedWithSavedPassword ? (
              <p className="text-[11.5px] text-[var(--status-limited)]">
                用户名已变更，若新账号密码不同请同步输入新密码。
              </p>
            ) : hasSavedPassword && !password ? (
              <p className="text-[11.5px] text-[var(--muted-foreground)]">
                系统已保存密码且绝不回显；未修改地址时留空将沿用原密码。
              </p>
            ) : null}
          </div>
        </div>

        <div className="flex items-center justify-between gap-3 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/60 px-3.5 py-2.5">
          <div className="min-w-0">
            <p className="text-[13px] font-medium text-[var(--foreground)]">
              启用该 WebDAV 节点
            </p>
            <p className="text-[11.5px] text-[var(--muted-foreground)]">
              停用后将暂停该节点的上传与回读，待补传任务进入「节点已停用暂停」状态，不会转投其他节点。
            </p>
          </div>
          <StretchSwitch
            checked={enabled}
            onCheckedChange={setEnabled}
            disabled={testing}
            aria-label="启用该 WebDAV 节点"
          />
        </div>

        {validationError && (
          <div
            role="alert"
            className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/60 px-3 py-2 text-[12px] text-[var(--foreground)]"
          >
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
            <span className="break-all">{validationError}</span>
          </div>
        )}

        {testResult && (
          <div
            role="status"
            className="rounded-lg border border-[var(--border)] bg-[var(--canvas)]/70 px-3 py-2.5 text-[12px]"
          >
            <div className="flex flex-wrap items-center gap-1.5 font-medium">
              {testResult.ok ? (
                <CheckCircle2
                  className="size-4 shrink-0 text-[var(--status-normal)]"
                  aria-hidden="true"
                />
              ) : (
                <XCircle
                  className="size-4 shrink-0 text-[var(--status-abnormal)]"
                  aria-hidden="true"
                />
              )}
              <span
                className={
                  testResult.ok
                    ? 'text-[var(--status-normal)]'
                    : 'text-[var(--status-abnormal)]'
                }
              >
                {testResult.ok ? '连接测试成功' : '连接测试失败'}
              </span>
              {testResult.statusCode > 0 && (
                <span className="text-[var(--muted-foreground)] num-tabular">
                  · HTTP {testResult.statusCode}
                </span>
              )}
              <span className="text-[var(--muted-foreground)]">
                · 根目录{testResult.rootExists ? '已存在' : '待创建'}
              </span>
              {testResult.latencyMs > 0 && (
                <span className="text-[var(--muted-foreground)] num-tabular">
                  · {testResult.latencyMs} ms
                </span>
              )}
            </div>
            {testResult.message && (
              <p className="mt-1 break-all text-[11.5px] text-[var(--muted-foreground)]">
                {testResult.message}
              </p>
            )}
          </div>
        )}
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border)] px-5 py-3">
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={
            testing || typeof dataSource.testWebdavNode !== 'function'
          }
          onClick={() => void handleTest()}
        >
          {testing ? (
            <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
          ) : (
            <PlugZap className="size-3.5" aria-hidden="true" />
          )}
          <span>{testing ? '测试中…' : '测试连接'}</span>
        </Button>

        <div className="flex items-center gap-2">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            disabled={testing}
            onClick={onClose}
          >
            取消
          </Button>
          <Button type="submit" variant="primary" size="sm" disabled={testing}>
            {mode === 'create' ? '添加到草稿' : '更新节点草稿'}
          </Button>
        </div>
      </div>
    </form>
  )
}

export function WebdavNodeEditorDialog({
  open,
  mode,
  initialNode,
  savedBaselineNode,
  existingNodes,
  onOpenChange,
  onSubmit,
}: WebdavNodeEditorDialogProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        side="center"
        className="flex max-h-[90dvh] w-[min(600px,calc(100vw-20px))] flex-col overflow-hidden p-0"
      >
        {open && (
          <NodeEditorDialogBody
            key={`${mode}:${initialNode?.id ?? 'new'}`}
            mode={mode}
            initialNode={initialNode}
            savedBaselineNode={savedBaselineNode}
            existingNodes={existingNodes}
            onClose={() => onOpenChange(false)}
            onSubmit={onSubmit}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

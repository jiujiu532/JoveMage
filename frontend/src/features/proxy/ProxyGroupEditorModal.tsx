import * as React from 'react'
import {
  Activity,
  AlertTriangle,
  Layers,
  Loader2,
  Plus,
  RefreshCw,
  ShieldAlert,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  ProxyGroupRecord,
  ProxyGroupSaveInput,
  ProxyGroupSaveResult,
  ProxyGroupsListSnapshot,
  ProxyGroupStrategy,
  ProxyNodeInput,
  ProxyTestInput,
  ProxyTestResult,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import { cn } from '@/lib/utils'
import { EmptyState } from '@/components/console/EmptyState'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import {
  DEFAULT_NODE_CONCURRENCY,
  MASKED_PROXY_TEST_ERROR,
  MASKED_URL_VALIDATION_ERROR,
  MAX_NODE_CONCURRENCY,
  MAX_ROTATION_MINUTES,
  PROXY_STRATEGY_OPTIONS,
  classifyProxyError,
  containsMaskedProxyToken,
  createProxyIdempotencyKey,
  formatConcurrencyLabel,
  formatProxyTestError,
  formatProxyTestResult,
  formatStrategyLabel,
  hasAsciiSlugChar,
  hasProxyCredentials,
  parseStrictConcurrencyLimit,
  parseStrictRotationMinutes,
  restoreProxyFocus,
  validateCustomProxyUrl,
  type ProxyConnectivityFeedback,
} from './proxyHelpers'

export interface ProxyGroupEditorModalHandle {
  clearSensitiveInputs: () => void
}

export interface ProxyGroupEditorSession {
  mode: 'create' | 'edit'
  /** 编辑模式下冻结打开时的代理组快照；新建模式为 null */
  baseGroup: ProxyGroupRecord | null
  /** 冻结打开时的 proxy 域版本号（来自 listProxyGroups，与 settings 域严格隔离） */
  frozenGeneration: number
  /** 唯一打开序号，用于重置内部状态并阻断跨次迟到响应 */
  openSeq: number
}

export interface ProxyGroupEditorModalProps {
  editorSession: ProxyGroupEditorSession | null
  sessionEpoch: number
  /** 顶层存在未保存确认弹窗时阻止底层编辑器处理 Esc/外点 */
  overlayBlocked: boolean
  returnFocusTo: HTMLElement | null
  onSaveGroup: (input: ProxyGroupSaveInput) => Promise<ProxyGroupSaveResult>
  onReloadGroups: () => Promise<ProxyGroupsListSnapshot | null>
  onSavedSuccess: (result: ProxyGroupSaveResult) => Promise<void>
  onTestConnectivity?: (
    input: ProxyTestInput,
    signal?: AbortSignal,
  ) => Promise<ProxyTestResult>
  onRequestClose: () => void
  onForceClose: () => void
  onDirtyChange: (dirty: boolean) => void
  onSavingChange: (saving: boolean) => void
}

interface NodeDraft {
  clientKey: string
  /** 既有节点的稳定 ID；新建节点为空串 */
  id: string
  name: string
  url: string
  /** 既有节点打开时的原始脱敏 URL，用于识别“未改原值保留凭据”与“局部修改含遮罩” */
  originalUrl: string | null
  enabled: boolean
  concurrencyText: string
  notes: string
}

interface GroupFormDraft {
  id: string
  name: string
  strategy: ProxyGroupStrategy
  rotationText: string
  enabled: boolean
  notes: string
  nodes: NodeDraft[]
}

interface GroupConflictState {
  previousGeneration: number
  latestSnapshot: ProxyGroupsListSnapshot | null
  serverGroup: ProxyGroupRecord | null
  reloadError: string | null
  conflictGenerationHint: number | null
}

function buildInitialGroupDraft(
  baseGroup: ProxyGroupRecord | null,
): GroupFormDraft {
  if (!baseGroup) {
    return {
      id: '',
      name: '',
      strategy: 'request_random',
      rotationText: '0',
      enabled: true,
      notes: '',
      nodes: [],
    }
  }
  return {
    id: baseGroup.id,
    name: baseGroup.name,
    strategy: baseGroup.strategy,
    rotationText: String(baseGroup.rotationIntervalMinutes),
    enabled: baseGroup.enabled,
    notes: baseGroup.notes,
    nodes: baseGroup.nodes.map((node, idx) => ({
      clientKey: `existing-${node.id}-${idx}`,
      id: node.id,
      name: node.name,
      url: node.url,
      originalUrl: node.url,
      enabled: node.enabled,
      concurrencyText: String(node.imageConcurrencyLimit),
      notes: node.notes,
    })),
  }
}

function isGroupDraftDirty(
  baseline: GroupFormDraft,
  current: GroupFormDraft,
): boolean {
  if (
    baseline.id !== current.id ||
    baseline.name !== current.name ||
    baseline.strategy !== current.strategy ||
    baseline.rotationText !== current.rotationText ||
    baseline.enabled !== current.enabled ||
    baseline.notes !== current.notes ||
    baseline.nodes.length !== current.nodes.length
  ) {
    return true
  }
  for (let i = 0; i < baseline.nodes.length; i += 1) {
    const a = baseline.nodes[i]!
    const b = current.nodes[i]!
    if (
      a.id !== b.id ||
      a.name !== b.name ||
      a.url !== b.url ||
      a.enabled !== b.enabled ||
      a.concurrencyText !== b.concurrencyText ||
      a.notes !== b.notes
    ) {
      return true
    }
  }
  return false
}

interface ValidatedGroupSubmission {
  payload: Omit<ProxyGroupSaveInput, 'expectedGeneration' | 'idempotencyKey'>
  errors: {
    form?: string
    id?: string
    name?: string
    rotation?: string
    nodes: Record<string, { url?: string; concurrency?: string }>
  }
  valid: boolean
}

function validateGroupDraft(
  draft: GroupFormDraft,
  mode: 'create' | 'edit',
  options?: { targetDeletedOnServer?: boolean },
): ValidatedGroupSubmission {
  const errors: ValidatedGroupSubmission['errors'] = { nodes: {} }
  const targetDeletedOnServer = options?.targetDeletedOnServer === true

  const trimmedName = draft.name.trim()
  const trimmedId = draft.id.trim()

  if (!trimmedName) {
    errors.name = '请填写代理组名称。'
  }
  if (
    mode === 'create' &&
    trimmedName.length > 0 &&
    !hasAsciiSlugChar(trimmedId) &&
    !hasAsciiSlugChar(trimmedName)
  ) {
    errors.id = '纯非英文名称请填写包含英文或数字的代理组 ID（例如 office-us）。'
  }

  const rotationParsed = parseStrictRotationMinutes(draft.rotationText)
  if (!rotationParsed.ok) {
    errors.rotation = rotationParsed.error
  }

  const wireNodes: ProxyNodeInput[] = []
  for (const node of draft.nodes) {
    const nodeErr: { url?: string; concurrency?: string } = {}
    const trimmedUrl = node.url.trim()
    const isUnchangedExistingUrl =
      !targetDeletedOnServer &&
      node.originalUrl !== null &&
      trimmedUrl === node.originalUrl.trim()

    if (!isUnchangedExistingUrl) {
      if (!trimmedUrl) {
        nodeErr.url = '请填写代理节点地址。'
      } else if (containsMaskedProxyToken(trimmedUrl)) {
        nodeErr.url = targetDeletedOnServer
          ? '原代理组已在服务端被删除，已遮罩口令无法复用，请重新输入完整代理地址。'
          : MASKED_URL_VALIDATION_ERROR
      } else {
        const urlErr = validateCustomProxyUrl(trimmedUrl, '代理节点地址')
        if (urlErr) {
          nodeErr.url = urlErr
        }
      }
    } else if (!trimmedUrl) {
      nodeErr.url = '请填写代理节点地址。'
    }

    const concParsed = parseStrictConcurrencyLimit(node.concurrencyText)
    if (!concParsed.ok) {
      nodeErr.concurrency = concParsed.error
    }

    if (nodeErr.url || nodeErr.concurrency) {
      errors.nodes[node.clientKey] = nodeErr
    } else if (concParsed.ok) {
      wireNodes.push({
        ...(node.id ? { id: node.id } : {}),
        name: node.name.trim(),
        url: trimmedUrl,
        enabled: node.enabled,
        imageConcurrencyLimit: concParsed.value,
        notes: node.notes.trim(),
      })
    }
  }

  const hasErrors = Boolean(
    errors.form ||
      errors.id ||
      errors.name ||
      errors.rotation ||
      Object.keys(errors.nodes).length > 0,
  )

  return {
    valid: !hasErrors,
    errors,
    payload: {
      ...(mode === 'edit'
        ? { id: draft.id.trim() }
        : trimmedId.length > 0
          ? { id: trimmedId }
          : {}),
      name: trimmedName,
      strategy: draft.strategy,
      rotationIntervalMinutes: rotationParsed.ok ? rotationParsed.value : 0,
      enabled: draft.enabled,
      notes: draft.notes.trim(),
      nodes: wireNodes,
      createOnly: mode === 'create',
    },
  }
}

interface ProxyGroupEditorModalBodyProps {
  editorSession: ProxyGroupEditorSession
  sessionEpoch: number
  onSaveGroup: (input: ProxyGroupSaveInput) => Promise<ProxyGroupSaveResult>
  onReloadGroups: () => Promise<ProxyGroupsListSnapshot | null>
  onSavedSuccess: (result: ProxyGroupSaveResult) => Promise<void>
  onTestConnectivity?: (
    input: ProxyTestInput,
    signal?: AbortSignal,
  ) => Promise<ProxyTestResult>
  onRequestClose: () => void
  onForceClose: () => void
  onDirtyChange: (dirty: boolean) => void
  onSavingChange: (saving: boolean) => void
}

const ProxyGroupEditorModalBody = React.forwardRef<
  ProxyGroupEditorModalHandle,
  ProxyGroupEditorModalBodyProps
>(function ProxyGroupEditorModalBody(
  {
    editorSession,
    sessionEpoch,
    onSaveGroup,
    onReloadGroups,
    onSavedSuccess,
    onTestConnectivity,
    onRequestClose,
    onForceClose,
    onDirtyChange,
    onSavingChange,
  },
  ref,
) {
  const [baseline, setBaseline] = React.useState<GroupFormDraft>(() =>
    buildInitialGroupDraft(editorSession.baseGroup),
  )
  const [draft, setDraft] = React.useState<GroupFormDraft>(() =>
    buildInitialGroupDraft(editorSession.baseGroup),
  )
  const [activeGeneration, setActiveGeneration] = React.useState<number>(
    editorSession.frozenGeneration,
  )
  const [fieldErrors, setFieldErrors] = React.useState<
    ValidatedGroupSubmission['errors']
  >({ nodes: {} })
  const [formAlert, setFormAlert] = React.useState<string | null>(null)
  const [conflictState, setConflictState] =
    React.useState<GroupConflictState | null>(null)
  const [serverTargetDeleted, setServerTargetDeleted] = React.useState(false)
  const [outcomeUnknownLocked, setOutcomeUnknownLocked] = React.useState(false)
  const [refreshingUnknown, setRefreshingUnknown] = React.useState(false)
  const [unknownRefreshError, setUnknownRefreshError] = React.useState<
    string | null
  >(null)
  const [saving, setSaving] = React.useState(false)
  const [testingNodes, setTestingNodes] = React.useState<
    Record<string, boolean>
  >({})
  const [nodeTestResults, setNodeTestResults] = React.useState<
    Record<string, ProxyConnectivityFeedback>
  >({})

  const nodeSeqRef = React.useRef(1)
  const savingRef = React.useRef(false)
  const opSeqRef = React.useRef(0)
  const mountedRef = React.useRef(true)
  const epochRef = React.useRef(sessionEpoch)
  const baselineRef = React.useRef(baseline)
  const draftRef = React.useRef(draft)
  const conflictStateRef = React.useRef<GroupConflictState | null>(conflictState)
  const testingNodeSetRef = React.useRef<Set<string>>(new Set())
  const nodeAbortMapRef = React.useRef<Map<string, AbortController>>(new Map())
  const nodeProbeSeqRef = React.useRef<Map<string, number>>(new Map())

  React.useLayoutEffect(() => {
    epochRef.current = sessionEpoch
    baselineRef.current = baseline
    draftRef.current = draft
    conflictStateRef.current = conflictState
  })

  React.useEffect(() => {
    mountedRef.current = true
    const abortMap = nodeAbortMapRef.current
    const activeSet = testingNodeSetRef.current
    const probeSeqMap = nodeProbeSeqRef.current
    return () => {
      mountedRef.current = false
      for (const [key, seq] of probeSeqMap.entries()) {
        probeSeqMap.set(key, seq + 1)
      }
      for (const controller of abortMap.values()) {
        controller.abort()
      }
      abortMap.clear()
      activeSet.clear()
    }
  }, [])

  const abortNodeTest = React.useCallback((clientKey: string) => {
    nodeProbeSeqRef.current.set(
      clientKey,
      (nodeProbeSeqRef.current.get(clientKey) ?? 0) + 1,
    )
    nodeAbortMapRef.current.get(clientKey)?.abort()
    nodeAbortMapRef.current.delete(clientKey)
    testingNodeSetRef.current.delete(clientKey)
    setTestingNodes((prev) => {
      if (!prev[clientKey]) return prev
      const next = { ...prev }
      delete next[clientKey]
      return next
    })
    setNodeTestResults((prev) => {
      if (!prev[clientKey]) return prev
      const next = { ...prev }
      delete next[clientKey]
      return next
    })
  }, [])

  const abortAllNodeTests = React.useCallback(() => {
    for (const [key, seq] of nodeProbeSeqRef.current.entries()) {
      nodeProbeSeqRef.current.set(key, seq + 1)
    }
    for (const controller of nodeAbortMapRef.current.values()) {
      controller.abort()
    }
    nodeAbortMapRef.current.clear()
    testingNodeSetRef.current.clear()
    setTestingNodes({})
    setNodeTestResults({})
  }, [])

  const updateConflictState = React.useCallback(
    (next: GroupConflictState | null) => {
      conflictStateRef.current = next
      setConflictState(next)
    },
    [],
  )

  const applyDraft = React.useCallback(
    (next: GroupFormDraft, nextBaseline?: GroupFormDraft) => {
      const compareBase = nextBaseline ?? baselineRef.current
      if (nextBaseline) {
        baselineRef.current = nextBaseline
        setBaseline(nextBaseline)
      } else {
        const curConflict = conflictStateRef.current
        if (
          curConflict?.latestSnapshot &&
          isValidGeneration(curConflict.latestSnapshot.generation)
        ) {
          setActiveGeneration(curConflict.latestSnapshot.generation)
          updateConflictState(null)
          setFormAlert(null)
        }
      }
      draftRef.current = next
      setDraft(next)
      onDirtyChange(isGroupDraftDirty(compareBase, next))
    },
    [onDirtyChange, updateConflictState],
  )

  const applySaving = React.useCallback(
    (next: boolean) => {
      savingRef.current = next
      setSaving(next)
      onSavingChange(next)
    },
    [onSavingChange],
  )

  React.useImperativeHandle(
    ref,
    () => ({
      clearSensitiveInputs: () => {
        abortAllNodeTests()
        setDraft((prev) => {
          const next = {
            ...prev,
            nodes: prev.nodes.map((node) =>
              hasProxyCredentials(node.url) ? { ...node, url: '' } : node,
            ),
          }
          draftRef.current = next
          return next
        })
      },
    }),
    [abortAllNodeTests],
  )

  const handleAddNode = () => {
    const seq = nodeSeqRef.current++
    const newNode: NodeDraft = {
      clientKey: `new-${seq}`,
      id: '',
      name: '',
      url: '',
      originalUrl: null,
      enabled: true,
      // 新建节点显式初始化为 30（与 Go DefaultNodeImageConcurrency 对齐）
      concurrencyText: String(DEFAULT_NODE_CONCURRENCY),
      notes: '',
    }
    setFormAlert(null)
    applyDraft({
      ...draft,
      nodes: [...draft.nodes, newNode],
    })
  }

  const handleRemoveNode = (clientKey: string) => {
    abortNodeTest(clientKey)
    setFormAlert(null)
    setFieldErrors((prev) => {
      const nextNodes = { ...prev.nodes }
      delete nextNodes[clientKey]
      return { ...prev, nodes: nextNodes }
    })
    applyDraft({
      ...draft,
      nodes: draft.nodes.filter((n) => n.clientKey !== clientKey),
    })
  }

  const handleUpdateNode = (
    clientKey: string,
    patch: Partial<NodeDraft>,
  ) => {
    if (patch.url !== undefined) {
      abortNodeTest(clientKey)
    }
    setFormAlert(null)
    setFieldErrors((prev) => {
      if (!prev.nodes[clientKey]) return prev
      const nextNodes = { ...prev.nodes }
      delete nextNodes[clientKey]
      return { ...prev, nodes: nextNodes }
    })
    applyDraft({
      ...draft,
      nodes: draft.nodes.map((node) =>
        node.clientKey === clientKey ? { ...node, ...patch } : node,
      ),
    })
  }

  const handleTestNodeUrl = async (node: NodeDraft) => {
    if (!onTestConnectivity || testingNodeSetRef.current.has(node.clientKey)) {
      return
    }
    const trimmedUrl = node.url.trim()
    if (!trimmedUrl) {
      setNodeTestResults((prev) => ({
        ...prev,
        [node.clientKey]: {
          ok: false,
          status: 0,
          latencyMs: null,
          maskedProxy: '',
          summary: '无法测试',
          reason: '请先填写节点代理地址后再测试连通性。',
          checkedAt: null,
        },
      }))
      return
    }
    if (containsMaskedProxyToken(trimmedUrl)) {
      setNodeTestResults((prev) => ({
        ...prev,
        [node.clientKey]: {
          ok: false,
          status: 0,
          latencyMs: null,
          maskedProxy: '',
          summary: '需完整地址',
          reason: MASKED_PROXY_TEST_ERROR,
          checkedAt: null,
        },
      }))
      return
    }
    const urlErr = validateCustomProxyUrl(trimmedUrl, '代理节点地址')
    if (urlErr) {
      setNodeTestResults((prev) => ({
        ...prev,
        [node.clientKey]: {
          ok: false,
          status: 0,
          latencyMs: null,
          maskedProxy: '',
          summary: '地址无效',
          reason: urlErr,
          checkedAt: null,
        },
      }))
      return
    }

    nodeAbortMapRef.current.get(node.clientKey)?.abort()
    const controller = new AbortController()
    nodeAbortMapRef.current.set(node.clientKey, controller)
    testingNodeSetRef.current.add(node.clientKey)

    const seq = (nodeProbeSeqRef.current.get(node.clientKey) ?? 0) + 1
    nodeProbeSeqRef.current.set(node.clientKey, seq)
    const startEpoch = epochRef.current

    setTestingNodes((prev) => ({ ...prev, [node.clientKey]: true }))

    const nodeStillExists = () =>
      draftRef.current.nodes.some((item) => item.clientKey === node.clientKey)

    try {
      const result = await onTestConnectivity(
        { proxyUrl: trimmedUrl },
        controller.signal,
      )
      if (
        controller.signal.aborted ||
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        nodeProbeSeqRef.current.get(node.clientKey) !== seq ||
        !nodeStillExists()
      ) {
        return
      }
      setNodeTestResults((prev) => ({
        ...prev,
        [node.clientKey]: formatProxyTestResult(result),
      }))
    } catch (error) {
      if (
        controller.signal.aborted ||
        isAbortError(error) ||
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        nodeProbeSeqRef.current.get(node.clientKey) !== seq ||
        !nodeStillExists()
      ) {
        return
      }
      setNodeTestResults((prev) => ({
        ...prev,
        [node.clientKey]: formatProxyTestError(error),
      }))
    } finally {
      if (nodeAbortMapRef.current.get(node.clientKey) === controller) {
        nodeAbortMapRef.current.delete(node.clientKey)
      }
      if (nodeProbeSeqRef.current.get(node.clientKey) === seq) {
        testingNodeSetRef.current.delete(node.clientKey)
        if (mountedRef.current) {
          setTestingNodes((prev) => {
            if (!prev[node.clientKey]) return prev
            const next = { ...prev }
            delete next[node.clientKey]
            return next
          })
        }
      }
    }
  }

  const hasMaskedNodeUrl = draft.nodes.some((node) =>
    containsMaskedProxyToken(node.url),
  )
  const isTargetDeletedOnServer =
    editorSession.mode === 'edit' &&
    (serverTargetDeleted ||
      (conflictState !== null &&
        conflictState.latestSnapshot !== null &&
        conflictState.serverGroup === null))
  const deletedTargetMaskedUrlsBlocked =
    isTargetDeletedOnServer && hasMaskedNodeUrl

  const submitWithGeneration = async (targetGeneration: number) => {
    if (savingRef.current || outcomeUnknownLocked) return
    if (!isValidGeneration(targetGeneration)) {
      setFormAlert('缺少有效的 proxy 域版本号，已阻止提交，请刷新列表后重试。')
      return
    }

    const validation = validateGroupDraft(draft, editorSession.mode, {
      targetDeletedOnServer: isTargetDeletedOnServer,
    })
    setFieldErrors(validation.errors)
    if (!validation.valid) {
      setFormAlert('请先修正表单中标红的校验错误。')
      return
    }

    updateConflictState(null)
    setFormAlert(null)
    const opSeq = ++opSeqRef.current
    const startEpoch = epochRef.current
    const idempotencyKey = createProxyIdempotencyKey('proxy-group')
    applySaving(true)

    try {
      const result = await onSaveGroup({
        ...validation.payload,
        expectedGeneration: targetGeneration,
        idempotencyKey,
      })

      if (
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== opSeqRef.current
      ) {
        return
      }

      if (result.degraded) {
        toast.warning('代理组已保存，但备份文件写入降级，请检查磁盘与权限')
      } else {
        toast.success(
          editorSession.mode === 'create' ? '代理组已创建' : '代理组已更新',
        )
      }

      // 清理表单内存态并刷新查询与 F2 账号分组代理候选
      onDirtyChange(false)
      applySaving(false)
      await onSavedSuccess(result)
      if (mountedRef.current && epochRef.current === startEpoch) {
        onForceClose()
      }
    } catch (error) {
      if (
        isAbortError(error) ||
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== opSeqRef.current
      ) {
        return
      }

      const classified = classifyProxyError(
        error,
        editorSession.mode === 'create'
          ? '创建代理组失败，请检查输入后重试。'
          : '保存代理组失败，请检查输入后重试。',
      )

      if (classified.kind === 'outcome_unknown') {
        updateConflictState(null)
        setUnknownRefreshError(null)
        setOutcomeUnknownLocked(true)
        setFormAlert(classified.message)
        toast.error('保存结果未知，已锁定提交，请刷新列表核对')
        return
      }

      if (classified.kind === 'idempotency_conflict') {
        updateConflictState(null)
        setFormAlert(classified.message)
        toast.error('幂等键冲突，系统不会自动重放，请先核对状态')
        return
      }

      if (classified.kind === 'generation_conflict') {
        // 保留整组草稿，立即重载权威 listProxyGroups，绝不自动合并节点或策略
        let latestSnapshot: ProxyGroupsListSnapshot | null = null
        let reloadErrMsg: string | null = null
        try {
          latestSnapshot = await onReloadGroups()
          if (!latestSnapshot) {
            reloadErrMsg = '未能读取服务端最新代理组列表，请刷新后重试。'
          }
        } catch (reloadErr) {
          reloadErrMsg = classifyProxyError(
            reloadErr,
            '读取服务端最新代理组列表失败，请手动刷新后再试。',
          ).message
        }

        if (
          !mountedRef.current ||
          epochRef.current !== startEpoch ||
          opSeq !== opSeqRef.current
        ) {
          return
        }

        const lookupId =
          editorSession.mode === 'edit'
            ? editorSession.baseGroup?.id ?? draft.id.trim()
            : draft.id.trim()
        const serverGroup =
          latestSnapshot && lookupId
            ? (latestSnapshot.groups.find((g) => g.id === lookupId) ?? null)
            : null

        setServerTargetDeleted(
          editorSession.mode === 'edit' &&
            latestSnapshot !== null &&
            serverGroup === null,
        )

        updateConflictState({
          previousGeneration: targetGeneration,
          latestSnapshot,
          serverGroup,
          reloadError: reloadErrMsg,
          conflictGenerationHint: classified.conflictGeneration,
        })
        setFormAlert(classified.message)
        toast.warning('代理组版本冲突（409），草稿已保留，请核对服务端最新内容')
        return
      }

      // 400 validation_error（含重复 ID）等明确业务拒绝：清空旧冲突面板，保留草稿与可见错误提示供修正
      updateConflictState(null)
      setFormAlert(classified.message)
      toast.error(classified.message)
    } finally {
      if (mountedRef.current && opSeq === opSeqRef.current) {
        applySaving(false)
      }
    }
  }

  const handleFormSubmit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    void submitWithGeneration(activeGeneration)
  }

  const handleDiscardAndLoadLatest = () => {
    if (!conflictState) return
    abortAllNodeTests()
    if (
      editorSession.mode === 'edit' &&
      conflictState.latestSnapshot &&
      !conflictState.serverGroup
    ) {
      toast.info('该代理组已在服务端被删除，已关闭编辑器')
      onDirtyChange(false)
      onForceClose()
      return
    }
    if (
      conflictState.serverGroup &&
      conflictState.latestSnapshot &&
      isValidGeneration(conflictState.latestSnapshot.generation)
    ) {
      const nextInitial = buildInitialGroupDraft(conflictState.serverGroup)
      setActiveGeneration(conflictState.latestSnapshot.generation)
      setServerTargetDeleted(false)
      updateConflictState(null)
      setFormAlert(null)
      setFieldErrors({ nodes: {} })
      applyDraft(nextInitial, nextInitial)
      toast.info('已放弃本地草稿并载入服务端最新代理组')
      return
    }
    if (
      conflictState.latestSnapshot &&
      isValidGeneration(conflictState.latestSnapshot.generation)
    ) {
      setActiveGeneration(conflictState.latestSnapshot.generation)
      setServerTargetDeleted(false)
      updateConflictState(null)
      setFormAlert(null)
      setFieldErrors({ nodes: {} })
      const resetBase = buildInitialGroupDraft(editorSession.baseGroup)
      applyDraft(resetBase, resetBase)
      toast.info('已放弃本地草稿并重置为最新基线')
      return
    }
    // 兜底：409 重载列表失败（latestSnapshot === null）时恢复至打开前初始基线并解除冲突禁用态
    setActiveGeneration(editorSession.frozenGeneration)
    setServerTargetDeleted(false)
    updateConflictState(null)
    setFormAlert(null)
    setFieldErrors({ nodes: {} })
    const fallbackBase = buildInitialGroupDraft(editorSession.baseGroup)
    applyDraft(fallbackBase, fallbackBase)
    toast.info('已放弃本地草稿，恢复至打开前的初始内容')
  }

  const handleConflictContinueEditing = () => {
    if (
      !conflictState?.latestSnapshot ||
      !isValidGeneration(conflictState.latestSnapshot.generation)
    ) {
      return
    }
    const nextGen = conflictState.latestSnapshot.generation
    setActiveGeneration(nextGen)
    updateConflictState(null)
    setFormAlert(null)
    toast.info(`已切换至最新基线 v${nextGen}，可继续核对与编辑草稿`)
  }

  const handleConflictResubmit = () => {
    if (
      deletedTargetMaskedUrlsBlocked ||
      !conflictState?.latestSnapshot ||
      !isValidGeneration(conflictState.latestSnapshot.generation)
    ) {
      return
    }
    const nextGen = conflictState.latestSnapshot.generation
    setActiveGeneration(nextGen)
    updateConflictState(null)
    void submitWithGeneration(nextGen)
  }

  const handleRefreshAfterUnknown = async () => {
    if (refreshingUnknown) return
    const startEpoch = epochRef.current
    setRefreshingUnknown(true)
    setUnknownRefreshError(null)
    try {
      const latest = await onReloadGroups()
      if (!mountedRef.current || epochRef.current !== startEpoch) return
      if (latest) {
        toast.info('已刷新代理组列表，请核对刚才的操作是否已生效')
        onDirtyChange(false)
        onForceClose()
      } else {
        const msg = '未能读取最新代理组列表，当前锁定状态与草稿已保留，请稍后重试。'
        setUnknownRefreshError(msg)
        toast.error(msg)
      }
    } catch (error) {
      if (
        isAbortError(error) ||
        !mountedRef.current ||
        epochRef.current !== startEpoch
      ) {
        return
      }
      const classified = classifyProxyError(
        error,
        '刷新代理组列表失败，当前锁定状态与草稿已保留，请稍后重试。',
      )
      setUnknownRefreshError(classified.message)
      toast.error(classified.message)
    } finally {
      if (mountedRef.current && epochRef.current === startEpoch) {
        setRefreshingUnknown(false)
      }
    }
  }

  return (
    <>
      <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
        <div className="flex flex-wrap items-center gap-2">
          <DialogTitle>
            {editorSession.mode === 'create'
              ? '新建代理组'
              : `编辑代理组 · ${editorSession.baseGroup?.name ?? draft.id}`}
          </DialogTitle>
          <Badge
            variant="neutral"
            data-generation={activeGeneration}
            className="h-5 px-1.5 text-[11px] tabular-nums"
          >
            v{activeGeneration}
          </Badge>
        </div>
        <DialogDescription className="mt-1">
          {editorSession.mode === 'create'
            ? '配置调度策略与代理节点；新建节点默认并发上限为 30（0 表示不限）。'
            : '保存代理组配置与节点列表；未修改节点自动保留原凭据。'}
        </DialogDescription>
      </div>

      <form
        id="proxy-group-editor-form"
        aria-label={
          editorSession.mode === 'create' ? '新建代理组表单' : '编辑代理组表单'
        }
        onSubmit={handleFormSubmit}
        className="console-scroll flex-1 divide-y divide-[var(--border)] overflow-y-auto px-5"
      >
        {/* 未知结果锁定横幅 / 冲突 / 告警区 */}
        {(outcomeUnknownLocked ||
          conflictState ||
          (deletedTargetMaskedUrlsBlocked && !conflictState && !outcomeUnknownLocked) ||
          (formAlert && !conflictState && !outcomeUnknownLocked)) && (
          <div className="space-y-3 py-4">
            {/* 未知结果锁定横幅 */}
            {outcomeUnknownLocked && (
              <div
                role="alert"
                className="space-y-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-2.5 text-[12px]"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex min-w-0 items-start gap-2">
                    <ShieldAlert
                      className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <span>
                      本次保存结果未知，已锁定再次提交；请先刷新代理组列表核对是否已落盘。
                    </span>
                  </div>
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={refreshingUnknown}
                    onClick={() => void handleRefreshAfterUnknown()}
                  >
                    <RefreshCw
                      className={
                        refreshingUnknown ? 'size-3.5 animate-spin' : 'size-3.5'
                      }
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <span>{refreshingUnknown ? '刷新中…' : '刷新列表核对'}</span>
                  </Button>
                </div>
                {unknownRefreshError && (
                  <p className="border-t border-[var(--status-abnormal-border)]/70 pt-2 text-[var(--status-abnormal)]">
                    {unknownRefreshError}
                  </p>
                )}
              </div>
            )}

            {/* 409 版本冲突精简对比面板（避免压死下方节点表单） */}
            {conflictState && (
              <div
                role="alert"
                aria-label="代理组版本冲突对比"
                className="space-y-2.5 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/40 p-3 text-[12px]"
              >
                <div className="flex items-start gap-2">
                  <AlertTriangle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <div className="min-w-0 space-y-0.5">
                    <p className="font-medium text-[var(--foreground)] tabular-nums">
                      代理组版本已变更（原基线 v
                      {conflictState.previousGeneration}
                      {conflictState.latestSnapshot &&
                      isValidGeneration(conflictState.latestSnapshot.generation)
                        ? ` → 服务端最新 v${conflictState.latestSnapshot.generation}`
                        : conflictState.conflictGenerationHint !== null
                          ? ` → 服务端 v${conflictState.conflictGenerationHint}`
                          : ''}
                      ）
                    </p>
                    <p className="text-[var(--muted-foreground)]">
                      整组草稿已保留；可刷新基线继续编辑核对，或确认后按最新基线提交。
                    </p>
                  </div>
                </div>

                {conflictState.reloadError ? (
                  <div className="border-l-2 border-[var(--status-abnormal)] pl-3 text-[var(--status-abnormal)]">
                    {conflictState.reloadError}
                  </div>
                ) : conflictState.serverGroup ? (
                  <div className="grid grid-cols-1 gap-2 border-y border-[var(--border)] bg-[var(--card)]/75 px-3 py-2 sm:grid-cols-2">
                    <div className="space-y-0.5">
                      <p className="text-[11.5px] font-semibold text-[var(--muted-foreground)]">
                        服务端最新
                      </p>
                      <p className="truncate">
                        {conflictState.serverGroup.name}（
                        {conflictState.serverGroup.enabled ? '已启用' : '已停用'}
                        ）
                      </p>
                      <p className="text-[11.5px] text-[var(--muted-foreground)] tabular-nums">
                        {formatStrategyLabel(conflictState.serverGroup.strategy)} ·{' '}
                        {conflictState.serverGroup.nodes.length} 节点（启用{' '}
                        {
                          conflictState.serverGroup.nodes.filter((n) => n.enabled)
                            .length
                        }
                        ）
                      </p>
                    </div>

                    <div className="space-y-0.5 border-t border-[var(--border)] pt-2 sm:border-t-0 sm:border-l sm:pt-0 sm:pl-3">
                      <p className="text-[11.5px] font-semibold text-[var(--primary-text)]">
                        你的草稿
                      </p>
                      <p className="truncate">
                        {draft.name || '—'}（{draft.enabled ? '已启用' : '已停用'}
                        ）
                      </p>
                      <p className="text-[11.5px] text-[var(--muted-foreground)] tabular-nums">
                        {formatStrategyLabel(draft.strategy)} ·{' '}
                        {draft.nodes.length} 节点（启用{' '}
                        {draft.nodes.filter((n) => n.enabled).length}）
                      </p>
                    </div>
                  </div>
                ) : (
                  <div className="space-y-1.5">
                    <p className="border-y border-[var(--border)] bg-[var(--card)]/75 px-3 py-2 text-[var(--muted-foreground)]">
                      {editorSession.mode === 'edit'
                        ? '该代理组在服务端已被删除；确认提交将按当前草稿新建，或放弃并关闭。'
                        : '服务端代理配置版本号已更新，可刷新基线继续编辑或按最新基线提交。'}
                    </p>
                    {deletedTargetMaskedUrlsBlocked && (
                      <p className="border-l-2 border-[var(--status-abnormal)] pl-3 text-[var(--status-abnormal)]">
                        原代理组已在服务端被删除，草稿中仍包含已遮罩口令（[REDACTED]@）的节点地址；删除后已遮罩凭据无法再保留，请刷新基线后替换为完整新地址再提交，或放弃并关闭。
                      </p>
                    )}
                  </div>
                )}

                <div className="flex flex-wrap items-center justify-end gap-2">
                  <Button
                    variant="ghost"
                    size="sm"
                    disabled={saving}
                    onClick={handleDiscardAndLoadLatest}
                  >
                    {conflictState.reloadError !== null
                      ? '放弃草稿'
                      : '放弃草稿加载最新'}
                  </Button>
                  {conflictState.latestSnapshot &&
                    isValidGeneration(conflictState.latestSnapshot.generation) && (
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={saving || outcomeUnknownLocked}
                        onClick={handleConflictContinueEditing}
                      >
                        以最新基线继续编辑
                      </Button>
                    )}
                  <Button
                    variant="primary"
                    size="sm"
                    disabled={
                      saving ||
                      outcomeUnknownLocked ||
                      deletedTargetMaskedUrlsBlocked ||
                      !conflictState.latestSnapshot ||
                      !isValidGeneration(conflictState.latestSnapshot.generation)
                    }
                    onClick={handleConflictResubmit}
                  >
                    以最新基线提交草稿
                  </Button>
                </div>
              </div>
            )}

            {/* 服务端已删除目标且草稿仍含遮罩口令时的持久阻断提示 */}
            {deletedTargetMaskedUrlsBlocked &&
              !conflictState &&
              !outcomeUnknownLocked && (
                <div
                  role="alert"
                  className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-2.5 text-[12px] text-[var(--foreground)]"
                >
                  <AlertTriangle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>
                    原代理组已在服务端被删除，草稿中仍包含已遮罩口令（[REDACTED]@）的节点地址；删除后已遮罩凭据无法再保留，请将相关节点替换为完整新代理地址后再保存，或取消关闭。
                  </span>
                </div>
              )}

            {/* 常规表单错误提示 */}
            {formAlert && !conflictState && !outcomeUnknownLocked && (
              <div
                role="alert"
                className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-2.5 text-[12px] text-[var(--foreground)]"
              >
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>{formAlert}</span>
              </div>
            )}
          </div>
        )}

        {/* 基础信息分组 */}
        <div className="space-y-4 py-4">
          <div className="grid grid-cols-1 gap-3.5 sm:grid-cols-2">
            <div className="space-y-1.5">
              <label
                htmlFor="proxy-group-id"
                className="block text-[12.5px] font-medium text-[var(--foreground)]"
              >
                代理组 ID
                <span className="ml-1 font-normal text-[var(--muted-foreground)]">
                  {editorSession.mode === 'create' ? '（可选）' : '（只读）'}
                </span>
              </label>
              <Input
                id="proxy-group-id"
                aria-label="代理组 ID"
                value={draft.id}
                disabled={editorSession.mode === 'edit' || saving}
                autoComplete="off"
                spellCheck={false}
                placeholder="留空按名称生成，例如 egress-us"
                className="font-mono text-[12.5px]"
                onChange={(event) => {
                  setFormAlert(null)
                  setFieldErrors((prev) => ({ ...prev, id: undefined }))
                  applyDraft({ ...draft, id: event.target.value })
                }}
              />
              {fieldErrors.id && (
                <p
                  role="alert"
                  className="text-[11.5px] text-[var(--status-abnormal)]"
                >
                  {fieldErrors.id}
                </p>
              )}
            </div>

            <div className="space-y-1.5">
              <label
                htmlFor="proxy-group-name"
                className="block text-[12.5px] font-medium text-[var(--foreground)]"
              >
                代理组名称
              </label>
              <Input
                id="proxy-group-name"
                aria-label="代理组名称"
                value={draft.name}
                disabled={saving}
                placeholder="例如：美西主力出口组"
                onChange={(event) => {
                  setFormAlert(null)
                  setFieldErrors((prev) => ({ ...prev, name: undefined }))
                  applyDraft({ ...draft, name: event.target.value })
                }}
              />
              {fieldErrors.name && (
                <p
                  role="alert"
                  className="text-[11.5px] text-[var(--status-abnormal)]"
                >
                  {fieldErrors.name}
                </p>
              )}
            </div>
          </div>

          <div className="grid grid-cols-1 gap-3.5 sm:grid-cols-2">
            <div className="space-y-1.5">
              <label
                htmlFor="proxy-group-strategy"
                className="block text-[12.5px] font-medium text-[var(--foreground)]"
              >
                调度策略
              </label>
              <Select
                value={draft.strategy}
                disabled={saving}
                onValueChange={(value) => {
                  setFormAlert(null)
                  applyDraft({
                    ...draft,
                    strategy: value as ProxyGroupStrategy,
                  })
                }}
              >
                <SelectTrigger
                  id="proxy-group-strategy"
                  aria-label="代理组调度策略"
                  className="w-full"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {PROXY_STRATEGY_OPTIONS.map((opt) => (
                    <SelectItem key={opt.value} value={opt.value}>
                      {opt.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            <div className="space-y-1.5">
              <label
                htmlFor="proxy-group-rotation"
                className="block text-[12.5px] font-medium text-[var(--foreground)]"
              >
                轮换间隔（分钟，0–{MAX_ROTATION_MINUTES}）
              </label>
              <Input
                id="proxy-group-rotation"
                aria-label="轮换间隔分钟"
                inputMode="decimal"
                value={draft.rotationText}
                disabled={saving}
                placeholder="0"
                className="tabular-nums"
                onChange={(event) => {
                  setFormAlert(null)
                  setFieldErrors((prev) => ({ ...prev, rotation: undefined }))
                  applyDraft({ ...draft, rotationText: event.target.value })
                }}
              />
              {fieldErrors.rotation && (
                <p
                  role="alert"
                  className="text-[11.5px] text-[var(--status-abnormal)]"
                >
                  {fieldErrors.rotation}
                </p>
              )}
            </div>
          </div>

          <div className="space-y-1.5">
            <label
              htmlFor="proxy-group-notes"
              className="block text-[12.5px] font-medium text-[var(--foreground)]"
            >
              备注
              <span className="ml-1 font-normal text-[var(--muted-foreground)]">
                （可选）
              </span>
            </label>
            <Input
              id="proxy-group-notes"
              aria-label="代理组备注"
              value={draft.notes}
              disabled={saving}
              placeholder="说明机房位置、适用渠道或维护备注"
              onChange={(event) =>
                applyDraft({ ...draft, notes: event.target.value })
              }
            />
          </div>

          <div className="flex items-center justify-between gap-4 pt-1">
            <div className="min-w-0">
              <label
                htmlFor="proxy-group-enabled"
                className="block cursor-pointer text-[13px] font-medium text-[var(--foreground)]"
              >
                启用该代理组
              </label>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                停用后该代理组不会被调度选中。
              </p>
            </div>
            <StretchSwitch
              id="proxy-group-enabled"
              checked={draft.enabled}
              disabled={saving}
              aria-label="启用该代理组"
              onCheckedChange={(checked) =>
                applyDraft({ ...draft, enabled: checked })
              }
            />
          </div>
        </div>

        {/* 组内节点列表 */}
        <section
          aria-label="组内代理节点列表"
          className="space-y-3 py-4"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h3 className="text-[13.5px] font-semibold text-[var(--foreground)] tabular-nums">
                代理节点（{draft.nodes.length}）
              </h3>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                单节点并发支持 0–{MAX_NODE_CONCURRENCY}（0 不限，新节点默认{' '}
                {DEFAULT_NODE_CONCURRENCY}）。
              </p>
            </div>
            <Button
              variant="outline"
              size="sm"
              disabled={saving}
              onClick={handleAddNode}
            >
              <Plus
                className="size-3.5"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>添加节点</span>
            </Button>
          </div>

          {draft.nodes.length === 0 ? (
            <EmptyState
              variant="table"
              tone="neutral"
              icon={<Layers strokeWidth={1.75} />}
              title="暂无代理节点"
              description="添加出口节点后可按调度策略分配流量，新节点默认并发上限为 30。"
              className="min-h-32 py-6"
            />
          ) : (
            <div className="divide-y divide-[var(--border)] border-t border-[var(--border)]">
              {draft.nodes.map((node, idx) => {
                const nodeErr = fieldErrors.nodes[node.clientKey]
                const isMaskedExisting =
                  node.originalUrl !== null &&
                  containsMaskedProxyToken(node.originalUrl)
                const parsedConc = parseStrictConcurrencyLimit(
                  node.concurrencyText,
                )
                const isTestingNode = Boolean(testingNodes[node.clientKey])
                const nodeProbeResult = nodeTestResults[node.clientKey]

                return (
                  <div
                    key={node.clientKey}
                    className="space-y-3 py-4 first:pt-3.5 last:pb-1"
                    data-node-index={idx}
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-[12.5px] font-semibold text-[var(--foreground)] tabular-nums">
                          节点 #{idx + 1}
                        </span>
                        {parsedConc.ok && (
                          <Badge
                            variant={
                              parsedConc.value === 0 ? 'info' : 'neutral'
                            }
                            className="h-5 px-1.5 text-[11px]"
                          >
                            {formatConcurrencyLabel(parsedConc.value)}
                          </Badge>
                        )}
                      </div>

                      <div className="flex flex-wrap items-center gap-2">
                        {onTestConnectivity && (
                          <Button
                            type="button"
                            variant="outline"
                            size="xs"
                            disabled={saving || isTestingNode}
                            aria-busy={isTestingNode || undefined}
                            aria-label={`测试节点 ${idx + 1} 连通性`}
                            onClick={() => void handleTestNodeUrl(node)}
                            className="h-7 px-2 text-[11.5px]"
                          >
                            {isTestingNode ? (
                              <Loader2
                                className="size-3 animate-spin"
                                strokeWidth={1.75}
                                aria-hidden="true"
                              />
                            ) : (
                              <Activity
                                className="size-3"
                                strokeWidth={1.75}
                                aria-hidden="true"
                              />
                            )}
                            <span>
                              {isTestingNode ? '测试中…' : '测试连通性'}
                            </span>
                          </Button>
                        )}
                        <div className="inline-flex items-center gap-2">
                          <span className="text-[12px] text-[var(--muted-foreground)]">
                            {node.enabled ? '启用' : '停用'}
                          </span>
                          <StretchSwitch
                            size="sm"
                            checked={node.enabled}
                            disabled={saving}
                            aria-label={`启用节点 ${idx + 1}`}
                            onCheckedChange={(checked) =>
                              handleUpdateNode(node.clientKey, {
                                enabled: checked,
                              })
                            }
                          />
                        </div>
                        <Button
                          variant="danger-ghost"
                          size="sm"
                          disabled={saving}
                          aria-label={`移除节点 ${idx + 1}`}
                          onClick={() => handleRemoveNode(node.clientKey)}
                          className="h-7 px-2"
                        >
                          <Trash2
                            className="size-3.5"
                            strokeWidth={1.75}
                            aria-hidden="true"
                          />
                          <span>移除</span>
                        </Button>
                      </div>
                    </div>

                    {nodeProbeResult && (
                      <div
                        role="status"
                        className={cn(
                          'flex flex-wrap items-center gap-x-2 gap-y-1 rounded-md px-2.5 py-1.5 text-[11.5px] tabular-nums',
                          nodeProbeResult.ok
                            ? 'bg-[var(--status-normal-bg)] text-[var(--status-normal)]'
                            : 'bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]',
                        )}
                      >
                        <span
                          aria-hidden="true"
                          className={cn(
                            'size-1.5 shrink-0 rounded-full',
                            nodeProbeResult.ok
                              ? 'bg-[var(--status-normal-bar)]'
                              : 'bg-[var(--status-abnormal-bar)]',
                          )}
                        />
                        <span className="font-medium">
                          {nodeProbeResult.ok
                            ? nodeProbeResult.summary
                            : `${nodeProbeResult.summary}：${nodeProbeResult.reason}`}
                        </span>
                        {nodeProbeResult.maskedProxy && (
                          <span className="font-mono text-[11px] opacity-85">
                            {nodeProbeResult.maskedProxy}
                          </span>
                        )}
                      </div>
                    )}

                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-12">
                      <div className="space-y-1 sm:col-span-4">
                        <label
                          htmlFor={`node-name-${node.clientKey}`}
                          className="block text-[12px] text-[var(--muted-foreground)]"
                        >
                          节点名称
                        </label>
                        <Input
                          id={`node-name-${node.clientKey}`}
                          aria-label={`节点 ${idx + 1} 名称`}
                          value={node.name}
                          disabled={saving}
                          placeholder={`节点 ${idx + 1}`}
                          onChange={(event) =>
                            handleUpdateNode(node.clientKey, {
                              name: event.target.value,
                            })
                          }
                        />
                      </div>

                      <div className="space-y-1 sm:col-span-5">
                        <label
                          htmlFor={`node-url-${node.clientKey}`}
                          className="block text-[12px] text-[var(--muted-foreground)]"
                        >
                          代理地址
                        </label>
                        <Input
                          id={`node-url-${node.clientKey}`}
                          aria-label={`节点 ${idx + 1} 地址`}
                          value={node.url}
                          disabled={saving}
                          autoComplete="off"
                          spellCheck={false}
                          placeholder="http://host:8080 或 socks5h://user:pass@host:1080"
                          className="font-mono text-[12px]"
                          onChange={(event) =>
                            handleUpdateNode(node.clientKey, {
                              url: event.target.value,
                            })
                          }
                        />
                        {isMaskedExisting &&
                          !isTargetDeletedOnServer &&
                          node.url.trim() === node.originalUrl?.trim() && (
                            <p className="text-[11px] text-[var(--muted-foreground)]">
                              保留原脱敏地址将沿用已存口令；修改请填写完整新地址。
                            </p>
                          )}
                        {isTargetDeletedOnServer &&
                          containsMaskedProxyToken(node.url) &&
                          !nodeErr?.url && (
                            <p
                              role="alert"
                              className="text-[11.5px] text-[var(--status-abnormal)]"
                            >
                              原代理组已在服务端被删除，已遮罩口令无法复用，请输入完整新代理地址。
                            </p>
                          )}
                        {nodeErr?.url && (
                          <p
                            role="alert"
                            className="text-[11.5px] text-[var(--status-abnormal)]"
                          >
                            {nodeErr.url}
                          </p>
                        )}
                      </div>

                      <div className="space-y-1 sm:col-span-3">
                        <label
                          htmlFor={`node-conc-${node.clientKey}`}
                          className="block text-[12px] text-[var(--muted-foreground)]"
                        >
                          生图并发上限
                        </label>
                        <Input
                          id={`node-conc-${node.clientKey}`}
                          aria-label={`节点 ${idx + 1} 并发上限`}
                          inputMode="numeric"
                          value={node.concurrencyText}
                          disabled={saving}
                          placeholder="30（0 不限）"
                          className="tabular-nums"
                          onChange={(event) =>
                            handleUpdateNode(node.clientKey, {
                              concurrencyText: event.target.value,
                            })
                          }
                        />
                        {nodeErr?.concurrency && (
                          <p
                            role="alert"
                            className="text-[11.5px] text-[var(--status-abnormal)]"
                          >
                            {nodeErr.concurrency}
                          </p>
                        )}
                      </div>
                    </div>

                    <div className="space-y-1">
                      <label
                        htmlFor={`node-notes-${node.clientKey}`}
                        className="block text-[12px] text-[var(--muted-foreground)]"
                      >
                        节点备注（可选）
                      </label>
                      <Input
                        id={`node-notes-${node.clientKey}`}
                        aria-label={`节点 ${idx + 1} 备注`}
                        value={node.notes}
                        disabled={saving}
                        placeholder="节点线路或供应商备注"
                        onChange={(event) =>
                          handleUpdateNode(node.clientKey, {
                            notes: event.target.value,
                          })
                        }
                      />
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </section>
      </form>

      <div className="flex flex-wrap items-center justify-end gap-2 border-t border-[var(--border)] px-5 py-3">
        <Button
          variant="ghost"
          size="sm"
          disabled={saving}
          onClick={onRequestClose}
        >
          取消
        </Button>
        <Button
          type="submit"
          form="proxy-group-editor-form"
          variant="primary"
          size="sm"
          disabled={
            saving ||
            outcomeUnknownLocked ||
            conflictState !== null ||
            deletedTargetMaskedUrlsBlocked
          }
          aria-busy={saving}
        >
          {saving && (
            <Loader2
              className="size-3.5 animate-spin"
              strokeWidth={1.75}
              aria-hidden="true"
            />
          )}
          <span>
            {saving
              ? '保存中…'
              : editorSession.mode === 'create'
                ? '创建代理组'
                : '保存代理组'}
          </span>
        </Button>
      </div>
    </>
  )
})

export const ProxyGroupEditorModal = React.forwardRef<
  ProxyGroupEditorModalHandle,
  ProxyGroupEditorModalProps
>(function ProxyGroupEditorModal(
  {
    editorSession,
    sessionEpoch,
    overlayBlocked,
    returnFocusTo,
    onSaveGroup,
    onReloadGroups,
    onSavedSuccess,
    onTestConnectivity,
    onRequestClose,
    onForceClose,
    onDirtyChange,
    onSavingChange,
  },
  ref,
) {
  const open = editorSession !== null
  const [isSaving, setIsSaving] = React.useState(false)
  const savingRef = React.useRef(false)
  const openRef = React.useRef(open)
  const mountedRef = React.useRef(true)
  const wasOpenRef = React.useRef(false)
  const handledCloseFocusRef = React.useRef(false)
  const focusTimerRef = React.useRef<number | null>(null)

  React.useLayoutEffect(() => {
    openRef.current = open
  })

  React.useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      if (focusTimerRef.current !== null) {
        window.clearTimeout(focusTimerRef.current)
        focusTimerRef.current = null
      }
    }
  }, [])

  const scheduleFocusRestore = React.useCallback(
    (target: HTMLElement | null) => {
      restoreProxyFocus(target)
      if (focusTimerRef.current !== null) {
        window.clearTimeout(focusTimerRef.current)
      }
      // Radix FocusScope 在卸载宏任务中触发顶层确认框的 onCloseAutoFocus；
      // 若与顶层确认框同帧关闭，确认框对已卸载“取消”按钮的兜底回焦会覆盖到标题，
      // 在紧随其后的宏任务中将焦点准确归还给原触发按钮。
      focusTimerRef.current = window.setTimeout(() => {
        focusTimerRef.current = null
        if (!mountedRef.current || openRef.current) return
        const active = document.activeElement
        if (
          active === null ||
          active === document.body ||
          active.id === 'console-page-heading'
        ) {
          restoreProxyFocus(target)
        }
      }, 0)
    },
    [],
  )

  React.useEffect(() => {
    if (open) {
      if (focusTimerRef.current !== null) {
        window.clearTimeout(focusTimerRef.current)
        focusTimerRef.current = null
      }
      wasOpenRef.current = true
      handledCloseFocusRef.current = false
      return
    }
    if (wasOpenRef.current) {
      wasOpenRef.current = false
      if (!handledCloseFocusRef.current) {
        handledCloseFocusRef.current = true
        scheduleFocusRestore(returnFocusTo)
      }
    }
  }, [open, returnFocusTo, scheduleFocusRestore])

  const handleSavingChange = React.useCallback(
    (next: boolean) => {
      savingRef.current = next
      setIsSaving(next)
      onSavingChange(next)
    },
    [onSavingChange],
  )

  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) {
          if (savingRef.current || overlayBlocked) return
          onRequestClose()
        }
      }}
    >
      <DialogContent
        side="center"
        hideCloseButton={isSaving}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          handledCloseFocusRef.current = true
          scheduleFocusRestore(returnFocusTo)
        }}
        onEscapeKeyDown={(event) => {
          if (savingRef.current || overlayBlocked) {
            event.preventDefault()
          }
        }}
        onPointerDownOutside={(event) => {
          if (savingRef.current || overlayBlocked) {
            event.preventDefault()
          }
        }}
        onInteractOutside={(event) => {
          if (savingRef.current || overlayBlocked) {
            event.preventDefault()
          }
        }}
        className="flex max-h-[88dvh] w-[min(760px,calc(100vw-24px))] flex-col p-0"
      >
        {editorSession ? (
          <ProxyGroupEditorModalBody
            ref={ref}
            key={`${editorSession.mode}|${editorSession.baseGroup?.id ?? 'new'}|${editorSession.openSeq}|${sessionEpoch}`}
            editorSession={editorSession}
            sessionEpoch={sessionEpoch}
            onSaveGroup={onSaveGroup}
            onReloadGroups={onReloadGroups}
            onSavedSuccess={onSavedSuccess}
            onTestConnectivity={onTestConnectivity}
            onRequestClose={onRequestClose}
            onForceClose={onForceClose}
            onDirtyChange={onDirtyChange}
            onSavingChange={handleSavingChange}
          />
        ) : null}
      </DialogContent>
    </Dialog>
  )
})

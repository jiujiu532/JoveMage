import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  CheckCircle2,
  ClipboardList,
  ExternalLink,
  HardDrive,
  Loader2,
  ShieldAlert,
  ShieldCheck,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  ImageStorageSettingsSnapshot,
  ImageStorageSummary,
  StorageReconcileResult,
  StorageRetentionRunResult,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import {
  onForcedNavigationBypass,
  useUnsavedGuard,
} from '@/hooks/useUnsavedGuard'
import { formatReplicaDateTime } from '@/lib/mediaReplica'
import { cn } from '@/lib/utils'
import {
  ConfirmActionDialog,
  type ConfirmActionSummaryItem,
} from '@/components/console/ConfirmActionDialog'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  SearchableSelect,
  type SearchableSelectOption,
} from '@/components/ui/searchable-select'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import {
  formatGalleryBytes,
  formatGalleryMb,
} from '@/features/gallery/galleryHelpers'
import {
  classifyStorageError,
  formatNullableCount,
  formatRetentionDaysLabel,
  formatStorageModeLabel,
} from './storageHelpers'

export interface StorageMaintenancePageProps {
  onNavigateToNodes?: () => void
  onNavigateToTaskLogs?: () => void
}

const RECONCILE_ALL_ENABLED_NODES = '__all_enabled_nodes__'

/**
 * 存储管理子页 3：清理与核验（`/storage/maintenance`）。
 * - 副本一致性核验（`POST /api/images/reconcile`）：默认仅核验本地与私有暂存（`verify_remote=false`，远端零请求），
 *   需显式打开远端开关才校验远端 WebDAV 副本；缺失字段保持「未执行」绝不伪造为 0；
 * - 手动执行保留期清理（`POST /api/images/retention/run`）：高危二次确认弹窗列示当前已保存的真实清理范围，
 *   取消=零写入、超时/未知绝不自动重试、完成后展示三通道清理报告并标明已写管理审计。
 */
export function StorageMaintenancePage({
  onNavigateToNodes,
  onNavigateToTaskLogs,
}: StorageMaintenancePageProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()

  const [settings, setSettings] = useState<ImageStorageSettingsSnapshot | null>(
    null,
  )
  const [settingsLoading, setSettingsLoading] = useState(false)
  const [settingsError, setSettingsError] = useState('')

  const [diskSummary, setDiskSummary] = useState<ImageStorageSummary | null>(
    null,
  )
  const [diskError, setDiskError] = useState('')

  // 核验选项：默认 verifyRemote=false，远端零请求！
  const [verifyRemote, setVerifyRemote] = useState(false)
  const [reconcileNodeId, setReconcileNodeId] = useState(
    RECONCILE_ALL_ENABLED_NODES,
  )
  const [reconciling, setReconciling] = useState(false)
  const [reconcileResult, setReconcileResult] =
    useState<StorageReconcileResult | null>(null)
  const [reconcileError, setReconcileError] = useState('')

  // 手动保留期清理（高危二次确认，取消零写，超时绝不自动重试）
  const [retentionConfirmOpen, setRetentionConfirmOpen] = useState(false)
  const [runningRetention, setRunningRetention] = useState(false)
  const [retentionResult, setRetentionResult] =
    useState<StorageRetentionRunResult | null>(null)
  const [retentionError, setRetentionError] = useState('')
  const [retentionOutcomeUnknown, setRetentionOutcomeUnknown] = useState(false)

  const mountedRef = useRef(true)
  const sessionEpochRef = useRef(session.sessionEpoch)
  const readAbortRef = useRef<AbortController | null>(null)
  const writeAbortRef = useRef<AbortController | null>(null)

  useEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
  }, [session.sessionEpoch])

  const loadBaseline = useCallback(async () => {
    if (!auth.getSession().authenticated) return
    const startEpoch = sessionEpochRef.current
    readAbortRef.current?.abort()
    const controller = new AbortController()
    readAbortRef.current = controller
    setSettingsLoading(true)
    setSettingsError('')
    setDiskError('')

    const [settingsOutcome, diskOutcome] = await Promise.allSettled([
      typeof dataSource.getImageStorageSettings === 'function'
        ? dataSource.getImageStorageSettings(controller.signal)
        : Promise.resolve(null),
      typeof dataSource.getImageStorageSummary === 'function'
        ? dataSource.getImageStorageSummary(controller.signal)
        : Promise.resolve(null),
    ])

    if (
      !mountedRef.current ||
      controller.signal.aborted ||
      startEpoch !== sessionEpochRef.current
    ) {
      return
    }

    if (settingsOutcome.status === 'fulfilled') {
      setSettings(settingsOutcome.value)
    } else if (!isAbortError(settingsOutcome.reason)) {
      setSettingsError(
        classifyStorageError(settingsOutcome.reason, '读取当前存储策略失败')
          .message,
      )
    }

    if (diskOutcome.status === 'fulfilled') {
      setDiskSummary(diskOutcome.value)
    } else if (!isAbortError(diskOutcome.reason)) {
      setDiskError(
        classifyStorageError(diskOutcome.reason, '读取本地磁盘统计失败')
          .message,
      )
    }

    if (readAbortRef.current === controller) readAbortRef.current = null
    setSettingsLoading(false)
  }, [auth, dataSource])

  useEffect(() => {
    if (!session.authenticated) return
    let cancelled = false
    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current) return
      void loadBaseline()
    })
    return () => {
      cancelled = true
    }
  }, [session.authenticated, session.sessionEpoch, loadBaseline])

  useEffect(() => {
    mountedRef.current = true
    const abortAndWipe = () => {
      readAbortRef.current?.abort()
      readAbortRef.current = null
      writeAbortRef.current?.abort()
      writeAbortRef.current = null
      if (mountedRef.current) {
        setRetentionConfirmOpen(false)
        setReconcileResult(null)
        setRetentionResult(null)
        setReconcileError('')
        setRetentionError('')
        setRetentionOutcomeUnknown(false)
      }
    }
    const unsubBypass = onForcedNavigationBypass(abortAndWipe)
    let lastEpoch = auth.getSession().sessionEpoch
    let lastAuth = auth.getSession().authenticated
    const unsubAuth = auth.subscribe(() => {
      const next = auth.getSession()
      if (next.sessionEpoch !== lastEpoch || next.authenticated !== lastAuth) {
        lastEpoch = next.sessionEpoch
        lastAuth = next.authenticated
        abortAndWipe()
      }
    })
    const handlePageHide = () => abortAndWipe()
    if (typeof window !== 'undefined') {
      window.addEventListener('pagehide', handlePageHide)
    }
    return () => {
      mountedRef.current = false
      unsubBypass()
      unsubAuth()
      readAbortRef.current?.abort()
      writeAbortRef.current?.abort()
      if (typeof window !== 'undefined') {
        window.removeEventListener('pagehide', handlePageHide)
      }
    }
  }, [auth])

  // 保留期清理执行期间启用离页守卫（拦截子页切换、侧栏导航、浏览器后退与 beforeunload）
  const guard = useUnsavedGuard({
    active: runningRetention,
    bypass: !session.authenticated,
    shouldBypass: () => !auth.getSession().authenticated,
    onDiscard: () => {
      writeAbortRef.current?.abort()
      writeAbortRef.current = null
      setRetentionConfirmOpen(false)
    },
    onForcedBypass: () => {
      writeAbortRef.current?.abort()
      writeAbortRef.current = null
    },
    onPageHide: () => {
      writeAbortRef.current?.abort()
      writeAbortRef.current = null
    },
    dialog: {
      title: '保留期清理仍在执行中，确认离开？',
      description:
        '服务端可能仍在执行过期文件删除与审计写入；此时离开页面将中断回执展示，后续请先刷新磁盘状态或查看任务日志核对结果，切勿盲目重试。',
      confirmLabel: '确认离开',
      cancelLabel: '继续等待结果',
    },
  })

  const enabledNodeOptions = useMemo<SearchableSelectOption[]>(
    () =>
      (settings?.nodes ?? [])
        .filter((n) => n.enabled)
        .map((n) => ({
          value: n.id,
          label: `${n.name || n.id}（${n.id}）`,
          keywords: [n.id, n.name],
        })),
    [settings?.nodes],
  )

  const handleRunReconcile = async () => {
    if (
      reconciling ||
      runningRetention ||
      typeof dataSource.reconcileImageStorage !== 'function'
    ) {
      return
    }
    writeAbortRef.current?.abort()
    const controller = new AbortController()
    writeAbortRef.current = controller
    const startEpoch = sessionEpochRef.current
    setReconciling(true)
    setReconcileError('')

    try {
      const input =
        verifyRemote && reconcileNodeId !== RECONCILE_ALL_ENABLED_NODES
          ? { verifyRemote: true, nodeId: reconcileNodeId }
          : { verifyRemote }
      const res = await dataSource.reconcileImageStorage(
        input,
        controller.signal,
      )
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setReconcileResult(res)
      toast.success(
        verifyRemote
          ? '已完成本地、暂存与远端 WebDAV 副本核验'
          : '已完成本地与暂存副本核验（未触达远端 WebDAV）',
      )
      void loadBaseline()
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      const classified = classifyStorageError(err, '执行副本一致性核验失败')
      setReconcileError(classified.message)
      toast.error(classified.message)
    } finally {
      if (writeAbortRef.current === controller) writeAbortRef.current = null
      if (mountedRef.current) setReconciling(false)
    }
  }

  const handleConfirmRetentionRun = async () => {
    if (
      runningRetention ||
      reconciling ||
      !settings ||
      settingsLoading ||
      Boolean(settingsError) ||
      typeof dataSource.runImageRetention !== 'function'
    ) {
      return
    }
    writeAbortRef.current?.abort()
    const controller = new AbortController()
    writeAbortRef.current = controller
    const startEpoch = sessionEpochRef.current
    setRunningRetention(true)
    setRetentionError('')
    setRetentionOutcomeUnknown(false)

    try {
      const res = await dataSource.runImageRetention(controller.signal)
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setRetentionConfirmOpen(false)
      setRetentionResult(res)
      const totalErrors =
        res.local.errors + res.remote.errors + res.thumbnails.errors
      if (totalErrors > 0) {
        toast.warning(
          `保留期清理完成但存在 ${totalErrors} 项错误（本地删 ${res.local.removed}、远端删 ${res.remote.removed}、缩略图删 ${res.thumbnails.removed}，请核对清理报告）`,
        )
      } else {
        toast.success(
          `保留期清理完成（本地删 ${res.local.removed}、远端删 ${res.remote.removed}、缩略图删 ${res.thumbnails.removed}，已写入审计日志）`,
        )
      }
      void loadBaseline()
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setRetentionConfirmOpen(false)
      const classified = classifyStorageError(err, '执行保留期清理失败')
      setRetentionError(classified.message)
      setRetentionOutcomeUnknown(classified.outcomeUnknown)
      toast.error(classified.message)
    } finally {
      if (writeAbortRef.current === controller) writeAbortRef.current = null
      if (mountedRef.current) setRunningRetention(false)
    }
  }

  const retentionConfirmItems = useMemo<ConfirmActionSummaryItem[]>(() => {
    if (!settings) {
      return [
        {
          label: '当前清理范围',
          value: '按服务端已保存策略执行（未加载到本地预览）',
          tone: 'warning',
        },
      ]
    }
    return [
      {
        label: '当前存储模式',
        value: formatStorageModeLabel(settings.mode),
      },
      {
        label: '本地正式原图保留期',
        value:
          settings.localRetentionDays === 0
            ? '永久保留（本次不删除本地原图）'
            : `清理超过 ${settings.localRetentionDays} 天的已到期本地原图`,
        tone: settings.localRetentionDays > 0 ? 'warning' : 'default',
      },
      {
        label: '缩略图缓存保留期',
        value:
          settings.thumbnailRetentionDays === 0
            ? '永久保留（本次不删除缩略图）'
            : `清理超过 ${settings.thumbnailRetentionDays} 天的缩略图缓存`,
        tone: settings.thumbnailRetentionDays > 0 ? 'warning' : 'default',
      },
      {
        label: 'WebDAV 远端原图清理',
        value:
          settings.webdavAutoCleanup && settings.webdavRetentionDays > 0
            ? `已开启 · 删除超过 ${settings.webdavRetentionDays} 天的已核验归属远端副本`
            : settings.webdavAutoCleanup
              ? '已开启但远端保留期为 0 天（本次不删除远端副本）'
              : '已关闭（远端 WebDAV 零删除）',
        tone:
          settings.webdavAutoCleanup && settings.webdavRetentionDays > 0
            ? 'danger'
            : 'default',
      },
    ]
  }, [settings])

  const retentionPolicyUnavailable =
    !settings || settingsLoading || Boolean(settingsError)
  const retentionTotalErrors = retentionResult
    ? retentionResult.local.errors +
      retentionResult.remote.errors +
      retentionResult.thumbnails.errors
    : 0
  const retentionHasErrors = retentionTotalErrors > 0

  const isFirstLoad = settingsLoading && settings === null && !settingsError
  const showSkeleton = useDelayedLoading(isFirstLoad, 150)

  return (
    <div className="space-y-4">
      {/* 顶部当前策略与本地空间条 */}
      <section
        aria-label="当前保留策略与磁盘概况"
        className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-[var(--border)] bg-[var(--card)] px-4 py-3 shadow-[var(--shadow-sm)]"
      >
        <div className="flex min-w-0 flex-wrap items-center gap-x-5 gap-y-1.5 text-[12.5px]">
          <span className="inline-flex items-center gap-1.5 font-medium text-[var(--foreground)]">
            <HardDrive className="size-4 text-[var(--primary-text)]" aria-hidden="true" />
            <span>
              {settings ? formatStorageModeLabel(settings.mode) : '策略加载中…'}
            </span>
          </span>
          {diskSummary ? (
            <span className="text-[var(--muted-foreground)] num-tabular">
              本地 {diskSummary.imageCount} 张（
              {formatGalleryBytes(diskSummary.imageSizeBytes)}） · 磁盘剩余{' '}
              {diskSummary.diskTotalMb > 0
                ? formatGalleryMb(diskSummary.diskFreeMb)
                : '不可用'}
            </span>
          ) : diskError ? (
            <span className="text-[var(--status-limited)]">
              磁盘统计不可用：{diskError}
            </span>
          ) : null}
        </div>
        <div className="flex shrink-0 items-center gap-2">
          {onNavigateToNodes && (
            <Button
              type="button"
              variant="outline"
              size="xs"
              onClick={onNavigateToNodes}
            >
              <ExternalLink className="size-3" aria-hidden="true" />
              <span>修改保留策略</span>
            </Button>
          )}
          <RefreshIconButton
            compact
            fetching={settingsLoading}
            label="刷新策略与空间"
            onRefresh={loadBaseline}
          />
        </div>
      </section>

      {showSkeleton ? (
        <div
          aria-label="正在加载清理与核验工作区骨架"
          className="grid grid-cols-1 gap-4 xl:grid-cols-2"
        >
          <div className="console-skeleton h-72 rounded-xl" />
          <div className="console-skeleton h-72 rounded-xl" />
        </div>
      ) : (
        <div className="grid grid-cols-1 gap-4 xl:grid-cols-2">
          {/* 卡片 1：副本一致性核验（默认 verify_remote=false，远端零请求） */}
          <section
            aria-label="副本一致性核验"
            className="flex flex-col justify-between gap-4 rounded-xl border border-[var(--border)] bg-[var(--card)] p-4 shadow-[var(--shadow-sm)]"
          >
            <div className="space-y-3.5">
              <div className="flex items-start justify-between gap-2">
                <div className="space-y-0.5">
                  <div className="flex items-center gap-2">
                    <ShieldCheck
                      className="size-4 text-[var(--primary-text)]"
                      aria-hidden="true"
                    />
                    <h2 className="text-[14px] font-semibold text-[var(--foreground)]">
                      副本一致性核验
                    </h2>
                  </div>
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    校验本地正式原图与私有暂存原图完整性（SHA-256），不重绘、不计费、不重置远端首次核验时间。
                  </p>
                </div>
                <Badge variant={verifyRemote ? 'limited' : 'normal'}>
                  {verifyRemote ? '含远端 WebDAV' : '仅本地与暂存'}
                </Badge>
              </div>

              <div className="flex items-center justify-between gap-3 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/60 px-3.5 py-3">
                <div className="min-w-0">
                  <p className="text-[13px] font-medium text-[var(--foreground)]">
                    同时核验远端 WebDAV 副本
                  </p>
                  <p className="text-[11.5px] text-[var(--muted-foreground)]">
                    默认关闭（远端零请求）；显式开启后才对已启用 WebDAV 节点发起远端对象完整性校验。
                  </p>
                </div>
                <StretchSwitch
                  checked={verifyRemote}
                  onCheckedChange={setVerifyRemote}
                  disabled={reconciling || runningRetention}
                  aria-label="同时核验远端 WebDAV 副本"
                />
              </div>

              {verifyRemote && (
                <div className="space-y-1.5">
                  <span className="block text-[12px] font-medium text-[var(--foreground)]">
                    远端核验范围（可选指定已启用节点）
                  </span>
                  <SearchableSelect
                    value={reconcileNodeId}
                    onValueChange={setReconcileNodeId}
                    options={enabledNodeOptions}
                    allOption={{
                      value: RECONCILE_ALL_ENABLED_NODES,
                      label: '全部已启用节点',
                    }}
                    placeholder="全部已启用节点"
                    searchPlaceholder="搜索已启用节点…"
                    emptyText="暂无已启用 WebDAV 节点"
                    ariaLabel="选择远端核验节点"
                    disabled={reconciling || runningRetention}
                    searchThreshold={8}
                    className="w-full"
                  />
                </div>
              )}

              {reconcileError && (
                <div
                  role="alert"
                  className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/60 px-3 py-2 text-[12px]"
                >
                  <AlertTriangle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                    aria-hidden="true"
                  />
                  <span>{reconcileError}</span>
                </div>
              )}

              {reconcileResult && (
                <div
                  role="status"
                  data-testid="reconcile-result-box"
                  className="space-y-2.5 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/60 p-3 text-[12px]"
                >
                  <div className="flex items-center gap-1.5 font-semibold text-[var(--foreground)]">
                    <CheckCircle2
                      className="size-4 text-[var(--status-normal)]"
                      aria-hidden="true"
                    />
                    <span>最近一次副本核验报告</span>
                  </div>

                  <dl className="grid grid-cols-2 gap-2 sm:grid-cols-4">
                    <div>
                      <dt className="text-[var(--muted-foreground)]">本地可用</dt>
                      <dd className="font-semibold num-tabular text-[var(--status-normal)]">
                        {reconcileResult.available}
                      </dd>
                    </div>
                    <div>
                      <dt className="text-[var(--muted-foreground)]">本地缺失</dt>
                      <dd className="font-semibold num-tabular text-[var(--status-abnormal)]">
                        {reconcileResult.missing}
                      </dd>
                    </div>
                    <div>
                      <dt className="text-[var(--muted-foreground)]">暂存可用</dt>
                      <dd className="font-medium num-tabular text-[var(--foreground)]">
                        {formatNullableCount(reconcileResult.stagingAvailable)}
                      </dd>
                    </div>
                    <div>
                      <dt className="text-[var(--muted-foreground)]">暂存缺失</dt>
                      <dd className="font-medium num-tabular text-[var(--foreground)]">
                        {formatNullableCount(reconcileResult.stagingMissing)}
                      </dd>
                    </div>
                  </dl>

                  <div className="border-t border-[var(--border)]/70 pt-2">
                    <p className="mb-1.5 text-[11.5px] font-medium text-[var(--muted-foreground)]">
                      远端 WebDAV 核验
                    </p>
                    {reconcileResult.remoteScanned === null ? (
                      <p className="text-[11.5px] text-[var(--subtle-foreground)]">
                        未执行远端核验（本次仅校验本地与暂存，远端零请求）。
                      </p>
                    ) : (
                      <dl className="grid grid-cols-2 gap-2 sm:grid-cols-3">
                        <div>
                          <dt className="text-[var(--muted-foreground)]">已扫描</dt>
                          <dd className="font-medium num-tabular">
                            {formatNullableCount(reconcileResult.remoteScanned)}
                          </dd>
                        </div>
                        <div>
                          <dt className="text-[var(--muted-foreground)]">核验一致</dt>
                          <dd className="font-medium num-tabular text-[var(--status-normal)]">
                            {formatNullableCount(reconcileResult.remoteVerified)}
                          </dd>
                        </div>
                        <div>
                          <dt className="text-[var(--muted-foreground)]">远端缺失</dt>
                          <dd className="font-medium num-tabular text-[var(--status-abnormal)]">
                            {formatNullableCount(reconcileResult.remoteMissing)}
                          </dd>
                        </div>
                        <div>
                          <dt className="text-[var(--muted-foreground)]">校验不匹配</dt>
                          <dd className="font-medium num-tabular text-[var(--status-abnormal)]">
                            {formatNullableCount(reconcileResult.remoteMismatch)}
                          </dd>
                        </div>
                        <div>
                          <dt className="text-[var(--muted-foreground)]">停用节点跳过</dt>
                          <dd className="font-medium num-tabular text-[var(--status-limited)]">
                            {formatNullableCount(
                              reconcileResult.remoteSkippedDisabled,
                            )}
                          </dd>
                        </div>
                        <div>
                          <dt className="text-[var(--muted-foreground)]">核验错误</dt>
                          <dd className="font-medium num-tabular text-[var(--status-abnormal)]">
                            {formatNullableCount(reconcileResult.remoteErrors)}
                          </dd>
                        </div>
                      </dl>
                    )}
                  </div>
                </div>
              )}
            </div>

            <div className="flex items-center justify-end border-t border-[var(--border)] pt-3">
              <Button
                type="button"
                variant="primary"
                size="sm"
                disabled={
                  reconciling ||
                  runningRetention ||
                  typeof dataSource.reconcileImageStorage !== 'function'
                }
                onClick={() => void handleRunReconcile()}
              >
                {reconciling ? (
                  <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                ) : (
                  <ShieldCheck className="size-3.5" aria-hidden="true" />
                )}
                <span>
                  {reconciling
                    ? '核验中…'
                    : verifyRemote
                      ? '执行本地 + 远端核验'
                      : '执行本地与暂存核验'}
                </span>
              </Button>
            </div>
          </section>

          {/* 卡片 2：手动执行保留期清理（高危二次强确认） */}
          <section
            aria-label="手动执行保留期清理"
            className="flex flex-col justify-between gap-4 rounded-xl border border-[var(--border)] bg-[var(--card)] p-4 shadow-[var(--shadow-sm)]"
          >
            <div className="space-y-3.5">
              <div className="flex items-start justify-between gap-2">
                <div className="space-y-0.5">
                  <div className="flex items-center gap-2">
                    <Trash2
                      className="size-4 text-[var(--status-abnormal)]"
                      aria-hidden="true"
                    />
                    <h2 className="text-[14px] font-semibold text-[var(--foreground)]">
                      手动执行保留期清理
                    </h2>
                  </div>
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    立即按已保存的三通道保留期巡检并实际删除已到期文件；未同步的唯一本地正式副本与待补传暂存件受保护。
                  </p>
                </div>
                <Badge variant="abnormal">高危操作</Badge>
              </div>

              {settingsError ? (
                <div
                  role="alert"
                  className="rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-3 py-2 text-[12px]"
                >
                  读取已保存保留策略失败：{settingsError}
                </div>
              ) : settings ? (
                <dl className="divide-y divide-[var(--border)]/70 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/60 px-3.5 text-[12.5px]">
                  <div className="flex items-center justify-between gap-2 py-2">
                    <dt className="text-[var(--muted-foreground)]">
                      本地正式原图保留期
                    </dt>
                    <dd className="font-medium num-tabular text-[var(--foreground)]">
                      {formatRetentionDaysLabel(settings.localRetentionDays)}
                    </dd>
                  </div>
                  <div className="flex items-center justify-between gap-2 py-2">
                    <dt className="text-[var(--muted-foreground)]">
                      缩略图缓存保留期
                    </dt>
                    <dd className="font-medium num-tabular text-[var(--foreground)]">
                      {formatRetentionDaysLabel(settings.thumbnailRetentionDays)}
                    </dd>
                  </div>
                  <div className="flex items-center justify-between gap-2 py-2">
                    <dt className="text-[var(--muted-foreground)]">
                      WebDAV 远端原图保留期
                    </dt>
                    <dd className="font-medium num-tabular text-[var(--foreground)]">
                      {formatRetentionDaysLabel(settings.webdavRetentionDays)}
                    </dd>
                  </div>
                  <div className="flex items-center justify-between gap-2 py-2">
                    <dt className="text-[var(--muted-foreground)]">
                      远端过期自动清理
                    </dt>
                    <dd>
                      <Badge
                        variant={
                          settings.webdavAutoCleanup ? 'limited' : 'normal'
                        }
                      >
                        {settings.webdavAutoCleanup ? '已开启' : '已关闭（零删除）'}
                      </Badge>
                    </dd>
                  </div>
                </dl>
              ) : null}

              {retentionError && (
                <div
                  role="alert"
                  data-testid="retention-error-banner"
                  className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/60 px-3 py-2.5 text-[12px]"
                >
                  <ShieldAlert
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                    aria-hidden="true"
                  />
                  <div className="space-y-0.5">
                    <p className="font-semibold">
                      {retentionOutcomeUnknown
                        ? '保留期清理结果未知（绝不自动重试）'
                        : '执行保留期清理失败'}
                    </p>
                    <p>{retentionError}</p>
                  </div>
                </div>
              )}

              {retentionResult && (
                <div
                  role="status"
                  data-testid="retention-result-box"
                  data-has-errors={retentionHasErrors ? 'true' : 'false'}
                  className={cn(
                    'space-y-2.5 rounded-xl border p-3 text-[12px]',
                    retentionHasErrors
                      ? 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45'
                      : 'border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/40',
                  )}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5 font-semibold text-[var(--foreground)]">
                      {retentionHasErrors ? (
                        <AlertTriangle
                          className="size-4 text-[var(--status-limited)]"
                          aria-hidden="true"
                        />
                      ) : (
                        <CheckCircle2
                          className="size-4 text-[var(--status-normal)]"
                          aria-hidden="true"
                        />
                      )}
                      <span>
                        {retentionHasErrors
                          ? `三通道清理报告（存在 ${retentionTotalErrors} 项错误，请核对）`
                          : '三通道清理报告'}
                      </span>
                    </div>
                    <div className="flex flex-wrap items-center gap-1.5">
                      {retentionHasErrors && (
                        <Badge variant="limited">
                          部分失败 · {retentionTotalErrors} 项错误
                        </Badge>
                      )}
                      <Badge variant="info">已写审计</Badge>
                      {onNavigateToTaskLogs && (
                        <Button
                          type="button"
                          variant="outline"
                          size="xs"
                          onClick={onNavigateToTaskLogs}
                        >
                          <ClipboardList className="size-3" aria-hidden="true" />
                          <span>查看任务日志</span>
                        </Button>
                      )}
                    </div>
                  </div>
                  <p className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                    执行时间：{formatReplicaDateTime(retentionResult.runAt)}
                  </p>

                  <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
                    <div className="rounded-lg border border-[var(--border)] bg-[var(--card)] p-2.5">
                      <p className="font-medium text-[var(--foreground)]">
                        本地原图
                      </p>
                      <p className="mt-1 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                        扫描 {retentionResult.local.scanned} · 删除{' '}
                        <strong className="text-[var(--foreground)]">
                          {retentionResult.local.removed}
                        </strong>
                      </p>
                      <p className="text-[11px] text-[var(--muted-foreground)] num-tabular">
                        保护未同步 {retentionResult.local.protectedUnsynced} ·
                        无时间戳跳过 {retentionResult.local.skippedNoTimestamp}
                      </p>
                      <p className="text-[11px] text-[var(--muted-foreground)] num-tabular">
                        错误{' '}
                        <strong
                          className={
                            retentionResult.local.errors > 0
                              ? 'text-[var(--status-abnormal)]'
                              : 'text-[var(--foreground)]'
                          }
                        >
                          {retentionResult.local.errors}
                        </strong>{' '}
                        · 释放{' '}
                        {formatGalleryBytes(retentionResult.local.freedBytes)}
                      </p>
                    </div>

                    <div className="rounded-lg border border-[var(--border)] bg-[var(--card)] p-2.5">
                      <p className="font-medium text-[var(--foreground)]">
                        远端 WebDAV
                      </p>
                      <p className="mt-1 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                        {retentionResult.remote.enabled ? '已启用' : '未启用'} ·
                        扫描 {retentionResult.remote.scanned} · 候选{' '}
                        {retentionResult.remote.candidates} · 删除{' '}
                        <strong className="text-[var(--foreground)]">
                          {retentionResult.remote.removed}
                        </strong>
                      </p>
                      <p className="text-[11px] text-[var(--muted-foreground)] num-tabular">
                        停用跳过 {retentionResult.remote.skippedDisabled} ·
                        无核验跳过 {retentionResult.remote.skippedNoVerifiedAt}
                      </p>
                      <p className="text-[11px] text-[var(--muted-foreground)] num-tabular">
                        保护：非归属 {retentionResult.remote.protectedUnowned} /
                        在途 {retentionResult.remote.protectedInFlight} / 校验不符{' '}
                        {retentionResult.remote.protectedMismatch}
                      </p>
                      <p className="text-[11px] text-[var(--muted-foreground)] num-tabular">
                        错误{' '}
                        <strong
                          className={
                            retentionResult.remote.errors > 0
                              ? 'text-[var(--status-abnormal)]'
                              : 'text-[var(--foreground)]'
                          }
                        >
                          {retentionResult.remote.errors}
                        </strong>{' '}
                        · 释放{' '}
                        {formatGalleryBytes(retentionResult.remote.freedBytes)}
                      </p>
                    </div>

                    <div className="rounded-lg border border-[var(--border)] bg-[var(--card)] p-2.5">
                      <p className="font-medium text-[var(--foreground)]">
                        缩略图缓存
                      </p>
                      <p className="mt-1 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                        扫描 {retentionResult.thumbnails.scanned} · 删除{' '}
                        <strong className="text-[var(--foreground)]">
                          {retentionResult.thumbnails.removed}
                        </strong>
                      </p>
                      <p className="text-[11px] text-[var(--muted-foreground)] num-tabular">
                        错误{' '}
                        <strong
                          className={
                            retentionResult.thumbnails.errors > 0
                              ? 'text-[var(--status-abnormal)]'
                              : 'text-[var(--foreground)]'
                          }
                        >
                          {retentionResult.thumbnails.errors}
                        </strong>{' '}
                        · 释放{' '}
                        {formatGalleryBytes(
                          retentionResult.thumbnails.freedBytes,
                        )}
                      </p>
                    </div>
                  </div>
                </div>
              )}
            </div>

            <div className="flex items-center justify-end border-t border-[var(--border)] pt-3">
              <Button
                type="button"
                variant="destructive"
                size="sm"
                disabled={
                  retentionPolicyUnavailable ||
                  runningRetention ||
                  reconciling ||
                  typeof dataSource.runImageRetention !== 'function'
                }
                title={
                  retentionPolicyUnavailable
                    ? '当前已保存保留策略尚未就绪，暂不可执行不可逆清理'
                    : undefined
                }
                onClick={() => setRetentionConfirmOpen(true)}
              >
                {runningRetention ? (
                  <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                ) : (
                  <Trash2 className="size-3.5" aria-hidden="true" />
                )}
                <span>
                  {runningRetention ? '清理执行中…' : '手动执行保留期清理'}
                </span>
              </Button>
            </div>
          </section>
        </div>
      )}

      {/* 高危二次强确认弹窗：清晰列示当前已保存的实际清理范围，取消=零写入 */}
      <ConfirmActionDialog
        open={retentionConfirmOpen}
        onOpenChange={(open) => {
          if (!runningRetention) setRetentionConfirmOpen(open)
        }}
        title="确认执行三通道保留期清理"
        description="即将按当前已保存的保留策略立即删除已过期文件。文件删除不可撤销，取消不会产生任何写入。"
        summaryItems={retentionConfirmItems}
        warningNote="双存储下未完成远端同步的唯一本地正式副本与待补传暂存件受保护；若请求超时或中断，绝不自动重试，请先刷新核对当前磁盘状态。本次操作将记入任务日志审计。"
        confirmLabel="确认立即清理"
        submittingLabel="清理中…"
        confirmVariant="destructive"
        submitting={runningRetention}
        confirmDisabled={retentionPolicyUnavailable}
        onConfirm={handleConfirmRetentionRun}
      />

      {/* 保留期清理执行期间离页守卫弹窗 */}
      <ConfirmActionDialog {...guard.dialogProps} />
    </div>
  )
}

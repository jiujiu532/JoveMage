import * as React from 'react'
import {
  AlertTriangle,
  ArrowRight,
  BookOpen,
  Check,
  Copy,
  Globe,
  Info,
  KeyRound,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  SlidersHorizontal,
} from 'lucide-react'
import { toast } from 'sonner'
import { Badge, type BadgeProps } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  SegmentedControl,
  type SegmentedOption,
} from '@/components/ui/segmented-control'
import type {
  ModelCatalogLineStatus,
  ModelCatalogSnapshot,
  SystemSettingsSnapshot,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { cn } from '@/lib/utils'
import {
  API_KEY_PLACEHOLDER,
  BASE_URL_PLACEHOLDER,
  DELETED_CHANNEL_IDS,
  buildChannelDirectoryView,
  buildDocsExamples,
} from './docsExamples'

export interface DocsPageProps {
  readonly onNavigateToKeys?: () => void
  readonly onNavigateToBasicSettings?: () => void
  readonly onNavigateToChatGptSettings?: () => void
}

type DocSectionId =
  | 'overview'
  | 'models'
  | 'generations'
  | 'edits'
  | 'media'
  | 'errors'

interface DocTocItem {
  readonly id: DocSectionId
  readonly order: string
  readonly title: string
  readonly shortTitle: string
}

const DOC_TOC_ITEMS: readonly DocTocItem[] = [
  {
    id: 'overview',
    order: '01',
    title: '地址、鉴权与模型目录',
    shortTitle: '01 地址与模型',
  },
  {
    id: 'models',
    order: '02',
    title: 'GET /v1/models',
    shortTitle: '02 模型列表',
  },
  {
    id: 'generations',
    order: '03',
    title: 'POST /v1/images/generations',
    shortTitle: '03 文生图',
  },
  {
    id: 'edits',
    order: '04',
    title: 'POST /v1/images/edits',
    shortTitle: '04 参考图编辑',
  },
  {
    id: 'media',
    order: '05',
    title: '私有图片与缩略图读取',
    shortTitle: '05 私图读取',
  },
  {
    id: 'errors',
    order: '06',
    title: '错误信封、幂等与运维边界',
    shortTitle: '06 错误与幂等',
  },
] as const

const DOC_SECTION_ID_SET: ReadonlySet<DocSectionId> = new Set(
  DOC_TOC_ITEMS.map((item) => item.id),
)

function resolveSectionIdFromHash(hash: string): DocSectionId | null {
  const cleaned = hash.replace(/^#/, '').trim()
  if (DOC_SECTION_ID_SET.has(cleaned as DocSectionId)) {
    return cleaned as DocSectionId
  }
  return null
}

function scrollToDocSection(id: DocSectionId) {
  const target = document.getElementById(id)
  if (target && typeof target.scrollIntoView === 'function') {
    const reduceMotion =
      typeof window !== 'undefined' &&
      typeof window.matchMedia === 'function' &&
      window.matchMedia('(prefers-reduced-motion: reduce)').matches
    target.scrollIntoView({
      behavior: reduceMotion ? 'auto' : 'smooth',
      block: 'start',
    })
  }
}

type GenerationExampleMode = 'b64_json' | 'url'
type EditExampleMode = 'multipart' | 'json'

const GENERATION_MODE_OPTIONS: readonly SegmentedOption<GenerationExampleMode>[] =
  [
    { value: 'b64_json', label: '默认 b64_json' },
    { value: 'url', label: '返回私有 url' },
  ]

const EDIT_MODE_OPTIONS: readonly SegmentedOption<EditExampleMode>[] = [
  { value: 'multipart', label: 'Multipart 多图 + 蒙版' },
  { value: 'json', label: 'JSON Base64' },
]

interface ErrorCodeRow {
  readonly status: string
  readonly tone: BadgeProps['variant']
  readonly codes: readonly string[]
  readonly summary: string
}

const ERROR_CODE_ROWS: readonly ErrorCodeRow[] = [
  {
    status: '400',
    tone: 'limited',
    codes: [
      'unknown_model',
      'invalid_request',
      'unsupported_operation',
      'missing_image',
      'invalid_image',
      'channel_disabled',
    ],
    summary:
      '未知或已删四渠道模型（绝不回落）；参数类型/长度/范围非法；渠道不支持编辑或在文生图传入参考图/multipart；编辑缺参考图、远程 URL 拒绝、图像头或蒙版尺寸异常；目标渠道已停用。',
  },
  {
    status: '401',
    tone: 'abnormal',
    codes: ['invalid_api_key'],
    summary:
      'type: "authentication_error"；缺失、无效或已停用/已轮换的独立应用 API Key；仅携带管理员 HttpOnly Cookie 调用 /v1/* 同样返回 401。',
  },
  {
    status: '403',
    tone: 'abnormal',
    codes: ['permission_denied', 'ip_not_allowed', 'verification_required'],
    summary:
      '应用 API Key 未授权目标渠道返回 403 permission_denied（若仅限定 ChatGPT allowed_routes 但该线路缺号则返回 503 no_available_account）；请求源 IP 命中全局或单密钥 IP/CIDR 策略返回 403 ip_not_allowed；上游要求人工验证暂停账号返回 403 verification_required。',
  },
  {
    status: '409',
    tone: 'limited',
    codes: [
      'idempotency_conflict',
      'request_in_progress',
      'verification_pending',
    ],
    summary:
      '同一 Idempotency-Key 被用于不同请求体或不同参考图指纹；同幂等键请求仍在执行中；或携带同幂等键重放处于待人工核验状态的任务（严禁自动重放或换键重提）。',
  },
  {
    status: '410',
    tone: 'limited',
    codes: ['image_unavailable'],
    summary:
      '备份恢复或历史清理后，携带同 Idempotency-Key 重放 /v1/images/* 时原历史产物文件已缺失且不可恢复。',
  },
  {
    status: '429',
    tone: 'limited',
    codes: [
      'rate_limit_exceeded',
      'insufficient_quota',
      'proxy_unavailable',
    ],
    summary:
      '触发渠道/账号冷却窗口或本地速率预算（遵循 Retry-After）；账号额度/积分不足或达单号每日软上限；或强制代理节点并发租约满载返回 429 proxy_unavailable（遵循 Retry-After，绝不静默直连）。',
  },
  {
    status: '503',
    tone: 'abnormal',
    codes: [
      'proxy_unavailable',
      'no_available_account',
      'circuit_open',
      'channel_unavailable',
      'maintenance_mode',
      'access_policy_unavailable',
      'setup_required',
      'image_unavailable',
      'verification_pending',
    ],
    summary:
      '强制代理出口不可解析或建连失败（绝不静默直连）；目标渠道或限定 allowed_routes 线路无可用账号；线路熔断；渠道未就绪；备份恢复维护模式；IP 访问控制策略加载或配置异常（access_policy_unavailable）；实例尚未完成首装（setup_required）；/v1/* 幂等重放读取存储暂不可用（image_unavailable，区别于私图 /images/* 的 detail 信封）；或上游已受理后客户端取消进入 verification_pending。',
  },
  {
    status: '500 / 502 / 504',
    tone: 'abnormal',
    codes: ['verification_pending', 'upstream_auth_failed', 'upstream_error'],
    summary:
      '首次提交窗口断连（502）或超时（504）且上游受理结果未知时直接返回 verification_pending，客户端必须按 error.code === "verification_pending" 禁止自动重试；upstream_auth_failed 表示 502 上游账号认证失效；upstream_error 表示 500/502/504 上游返回异常、损坏图片校验失败或内部处理错误。',
  },
]

const OPS_RISK_ROWS = [
  {
    level: 'R0 只读巡检',
    policy: '零上游消耗',
    tone: 'neutral' as const,
    description:
      '浏览概览、实时监控、账号池列表、模型目录、调用/系统日志、图库分页与本接口文档页。',
  },
  {
    level: 'R1 本地配置变更',
    policy: '即时/受控生效',
    tone: 'info' as const,
    description:
      '调整渠道开关、模型名与超时参数、签发/轮换应用 API 密钥、配置 IP/CIDR 访问控制与代理组。',
  },
  {
    level: 'R2 真实上游交互',
    policy: '需显式确认',
    tone: 'limited' as const,
    description:
      '管理员单图诊断（强制 confirm_quota_consumption=true 且固定 n=1）、账号 OAuth 续期与额度探活。',
  },
  {
    level: 'R3 破坏性操作',
    policy: '二次确认 + 锁定',
    tone: 'abnormal' as const,
    description:
      '删除账号、撤销删除应用密钥、删除历史日志，以及带维护模式锁定与安全快照回滚的原地覆盖恢复。',
  },
] as const

async function copyTextSafe(text: string): Promise<boolean> {
  if (
    typeof navigator !== 'undefined' &&
    navigator.clipboard &&
    typeof navigator.clipboard.writeText === 'function'
  ) {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch {
      return false
    }
  }
  return false
}

function isAbortLikeError(err: unknown): boolean {
  if (!err || typeof err !== 'object') {
    return false
  }
  const name = (err as { name?: unknown }).name
  return name === 'AbortError'
}

function formatLineStatusBadge(
  status: ModelCatalogLineStatus | 'fallback',
): { label: string; variant: BadgeProps['variant'] } {
  switch (status) {
    case 'ready':
      return { label: '就绪', variant: 'normal' }
    case 'unconfigured':
      return { label: '未配置', variant: 'limited' }
    case 'unavailable':
      return { label: '不可用', variant: 'abnormal' }
    case 'disabled':
      return { label: '已停用', variant: 'disabled' }
    case 'fallback':
    default:
      return { label: '参考目录', variant: 'neutral' }
  }
}

interface CopyableValueRowProps {
  readonly id: string
  readonly label: string
  readonly value: string
  readonly description?: string
  readonly badge?: React.ReactNode
  readonly copiedId: string | null
  readonly onCopy: (id: string, value: string, label: string) => void
  readonly valueTestId?: string
}

function CopyableValueRow({
  id,
  label,
  value,
  description,
  badge,
  copiedId,
  onCopy,
  valueTestId,
}: CopyableValueRowProps) {
  const isCopied = copiedId === id
  return (
    <div className="grid grid-cols-1 items-start gap-2.5 py-3.5 sm:grid-cols-[minmax(0,220px)_minmax(0,1fr)] sm:gap-5">
      <div className="min-w-0 space-y-1">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-[13px] font-medium text-[var(--foreground)]">
            {label}
          </span>
          {badge}
        </div>
        {description && (
          <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
            {description}
          </p>
        )}
      </div>
      <div className="flex min-w-0 items-center justify-between gap-2 rounded-lg border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
        <code
          data-testid={valueTestId}
          className="console-scroll min-w-0 flex-1 overflow-x-auto font-mono-tech text-[12.5px] whitespace-nowrap text-[var(--foreground)]"
        >
          {value}
        </code>
        <Button
          type="button"
          variant="ghost"
          size="xs"
          onClick={() => onCopy(id, value, label)}
          aria-label={`复制${label}`}
        >
          {isCopied ? (
            <Check
              className="size-3.5 text-[var(--status-normal)]"
              aria-hidden="true"
            />
          ) : (
            <Copy className="size-3.5" aria-hidden="true" />
          )}
          <span>{isCopied ? '已复制' : '复制'}</span>
        </Button>
      </div>
    </div>
  )
}

interface CodeSnippetBlockProps {
  readonly id: string
  readonly title: string
  readonly languageLabel: string
  readonly code: string
  readonly copiedId: string | null
  readonly onCopy: (id: string, value: string, label: string) => void
  readonly testId?: string
}

function CodeSnippetBlock({
  id,
  title,
  languageLabel,
  code,
  copiedId,
  onCopy,
  testId,
}: CodeSnippetBlockProps) {
  const isCopied = copiedId === id
  return (
    <div
      data-testid={testId}
      className="min-w-0 overflow-hidden rounded-lg border border-[var(--border)] bg-[var(--canvas)]"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border)] bg-[var(--muted)]/45 px-3.5 py-2">
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate text-[12px] font-medium text-[var(--foreground)]">
            {title}
          </span>
          <span className="rounded bg-[var(--card)] px-1.5 py-0.5 font-mono-tech text-[10.5px] text-[var(--muted-foreground)]">
            {languageLabel}
          </span>
        </div>
        <Button
          type="button"
          variant="ghost"
          size="xs"
          onClick={() => onCopy(id, code, title)}
          aria-label={`复制${title}`}
        >
          {isCopied ? (
            <Check
              className="size-3.5 text-[var(--status-normal)]"
              aria-hidden="true"
            />
          ) : (
            <Copy className="size-3.5" aria-hidden="true" />
          )}
          <span>{isCopied ? '已复制' : '复制代码'}</span>
        </Button>
      </div>
      <pre className="console-scroll min-w-0 overflow-x-auto p-3.5 font-mono-tech text-[12px] leading-[1.65] text-[var(--foreground)]">
        <code>{code}</code>
      </pre>
    </div>
  )
}

interface DocsSectionCardProps {
  readonly id: DocSectionId
  readonly order: string
  readonly title: string
  readonly subtitle: string
  readonly badges?: React.ReactNode
  readonly children: React.ReactNode
}

function DocsSectionCard({
  id,
  order,
  title,
  subtitle,
  badges,
  children,
}: DocsSectionCardProps) {
  return (
    <section
      id={id}
      aria-labelledby={`docs-heading-${id}`}
      className="min-w-0 scroll-mt-20 rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--elevation-sm)]"
    >
      <header className="space-y-2 border-b border-[var(--border)] px-4 py-4 sm:px-5">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-mono-tech text-[11.5px] font-semibold text-[var(--primary-text)]">
            {order}
          </span>
          <h2
            id={`docs-heading-${id}`}
            className="text-[15.5px] font-semibold tracking-[-0.01em] text-[var(--foreground)]"
          >
            {title}
          </h2>
          {badges && (
            <div className="flex flex-wrap items-center gap-1.5">{badges}</div>
          )}
        </div>
        <p className="text-[12.5px] leading-relaxed text-[var(--muted-foreground)]">
          {subtitle}
        </p>
      </header>
      <div className="min-w-0 space-y-5 px-4 py-4 sm:px-5 sm:py-5">
        {children}
      </div>
    </section>
  )
}

/**
 * C08 独立一级页面：`/docs` 完整只读接口文档与开发者接入指南。
 * - 严格只读：仅按需并行读取 `getSystemSettings` 与 `getModelCatalog`，零业务出站、零真实密钥明文；
 * - 精确对齐 Go 后端三条 `/v1` 业务接口、私有媒体归属读取、错误信封与安全边界；
 * - 所有配置派生字段经 `docsExamples.ts` 严格校验与 Shell/JSON 上下文转义，防范命令注入与前缀误拼。
 */
export function DocsPage({
  onNavigateToKeys,
  onNavigateToBasicSettings,
  onNavigateToChatGptSettings,
}: DocsPageProps) {
  const { dataSource } = useConsoleServices()

  const [settings, setSettings] = React.useState<SystemSettingsSnapshot | null>(
    null,
  )
  const [modelCatalog, setModelCatalog] =
    React.useState<ModelCatalogSnapshot | null>(null)
  const hasMetaSource = Boolean(
    dataSource.getSystemSettings || dataSource.getModelCatalog,
  )
  const [degradedReasons, setDegradedReasons] = React.useState<string[]>([])
  const [isLoadingMeta, setIsLoadingMeta] = React.useState(() => hasMetaSource)
  const hasPendingMetaStateRef = React.useRef(hasMetaSource)
  const [reloadTick, setReloadTick] = React.useState(0)

  const [activeSection, setActiveSection] = React.useState<DocSectionId>(() => {
    if (typeof window === 'undefined') {
      return 'overview'
    }
    return resolveSectionIdFromHash(window.location.hash) ?? 'overview'
  })
  const [generationMode, setGenerationMode] =
    React.useState<GenerationExampleMode>('b64_json')
  const [editMode, setEditMode] = React.useState<EditExampleMode>('multipart')
  const [copiedId, setCopiedId] = React.useState<string | null>(null)
  const copyTimerRef = React.useRef<number | null>(null)

  const effectiveIsLoadingMeta = hasMetaSource && isLoadingMeta
  const effectiveDegradedReasons = hasMetaSource ? degradedReasons : []

  React.useEffect(() => {
    hasPendingMetaStateRef.current = isLoadingMeta || degradedReasons.length > 0
  }, [isLoadingMeta, degradedReasons.length])

  React.useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
      }
    }
  }, [])

  React.useEffect(() => {
    const getSettings = dataSource.getSystemSettings
    const getCatalog = dataSource.getModelCatalog
    let active = true

    if (!getSettings && !getCatalog) {
      if (!hasPendingMetaStateRef.current) {
        return
      }
      void Promise.resolve().then(() => {
        if (!active) {
          return
        }
        setIsLoadingMeta(false)
        setDegradedReasons([])
      })
      return () => {
        active = false
      }
    }

    const controller = new AbortController()

    const tasks: Array<
      Promise<
        | { kind: 'settings'; value: SystemSettingsSnapshot }
        | { kind: 'catalog'; value: ModelCatalogSnapshot }
      >
    > = []

    if (getSettings) {
      tasks.push(
        getSettings(controller.signal).then((value) => ({
          kind: 'settings' as const,
          value,
        })),
      )
    }
    if (getCatalog) {
      tasks.push(
        getCatalog(controller.signal).then((value) => ({
          kind: 'catalog' as const,
          value,
        })),
      )
    }

    void Promise.allSettled(tasks).then((results) => {
      if (!active || controller.signal.aborted) {
        return
      }
      const nextReasons: string[] = []
      const taskKinds: Array<'settings' | 'catalog'> = []
      if (getSettings) taskKinds.push('settings')
      if (getCatalog) taskKinds.push('catalog')

      results.forEach((result, idx) => {
        const kind = taskKinds[idx]
        if (result.status === 'fulfilled') {
          if (result.value.kind === 'settings') {
            setSettings(result.value.value)
          } else {
            setModelCatalog(result.value.value)
          }
          return
        }
        if (isAbortLikeError(result.reason)) {
          return
        }
        if (kind === 'settings') {
          nextReasons.push('系统配置（base_url / 模型名）暂不可用，已使用默认参考值')
        } else {
          nextReasons.push('实时模型目录暂不可用，已展示内建参考模型清单')
        }
      })

      setDegradedReasons(nextReasons)
      setIsLoadingMeta(false)
    })

    return () => {
      active = false
      controller.abort()
    }
  }, [dataSource, reloadTick])

  React.useEffect(() => {
    if (typeof window === 'undefined') {
      return
    }
    const initialFromHash = resolveSectionIdFromHash(window.location.hash)
    if (initialFromHash) {
      scrollToDocSection(initialFromHash)
    }

    const handleHashChange = () => {
      const nextFromHash = resolveSectionIdFromHash(window.location.hash)
      if (nextFromHash) {
        setActiveSection(nextFromHash)
        scrollToDocSection(nextFromHash)
      }
    }
    window.addEventListener('hashchange', handleHashChange)
    return () => window.removeEventListener('hashchange', handleHashChange)
  }, [])

  React.useEffect(() => {
    if (
      typeof window === 'undefined' ||
      typeof IntersectionObserver === 'undefined'
    ) {
      return
    }
    const elements = DOC_TOC_ITEMS.map((item) =>
      document.getElementById(item.id),
    ).filter((el): el is HTMLElement => el !== null)
    if (elements.length === 0) {
      return
    }
    const scrollRoot =
      document.querySelector<HTMLElement>('[data-slot="app-canvas"]') ?? null
    const observer = new IntersectionObserver(
      (entries) => {
        const visible = entries
          .filter((entry) => entry.isIntersecting)
          .sort(
            (a, b) => a.boundingClientRect.top - b.boundingClientRect.top,
          )
        const topId = visible[0]?.target.id as DocSectionId | undefined
        if (topId) {
          setActiveSection(topId)
        }
      },
      { root: scrollRoot, rootMargin: '-64px 0px -65% 0px', threshold: 0 },
    )
    elements.forEach((el) => observer.observe(el))
    return () => observer.disconnect()
  }, [])

  const examples = React.useMemo(
    () =>
      buildDocsExamples({
        settings,
        modelCatalog,
      }),
    [settings, modelCatalog],
  )

  const channelDirectory = React.useMemo(
    () => buildChannelDirectoryView(modelCatalog, examples.chatGptModel),
    [modelCatalog, examples.chatGptModel],
  )

  const handleCopy = React.useCallback(
    async (id: string, text: string, label: string) => {
      const ok = await copyTextSafe(text)
      if (ok) {
        setCopiedId(id)
        toast.success(`已复制${label}`)
        if (copyTimerRef.current !== null) {
          window.clearTimeout(copyTimerRef.current)
        }
        copyTimerRef.current = window.setTimeout(() => {
          setCopiedId((prev) => (prev === id ? null : prev))
          copyTimerRef.current = null
        }, 1800)
      } else {
        toast.error('剪贴板复制失败，请手动选中复制')
      }
    },
    [],
  )

  const handleJumpSection = React.useCallback(
    (event: React.MouseEvent<HTMLAnchorElement>, id: DocSectionId) => {
      event.preventDefault()
      setActiveSection(id)
      if (typeof window !== 'undefined' && window.history?.replaceState) {
        try {
          window.history.replaceState(
            null,
            '',
            `${window.location.pathname}${window.location.search}#${id}`,
          )
        } catch {
          // 忽略受限环境下的 history 异常
        }
      }
      scrollToDocSection(id)
    },
    [],
  )

  const safetyWarnings = React.useMemo(() => {
    const warnings: string[] = []
    if (examples.baseUrl.warning) {
      warnings.push(examples.baseUrl.warning)
    }
    if (examples.chatGptModel.warning) {
      warnings.push(examples.chatGptModel.warning)
    }
    return warnings
  }, [examples.baseUrl.warning, examples.chatGptModel.warning])

  return (
    <div
      data-slot="docs-page"
      className="w-full max-w-[1120px] min-w-0 pb-14"
    >
      <div className="min-w-0 xl:grid xl:grid-cols-[minmax(0,1fr)_216px] xl:items-start xl:gap-8">
        <div className="min-w-0 space-y-5">
          {/* 顶部紧凑概览卡 */}
          <section
            aria-label="开发者接入文档概览"
            className="min-w-0 rounded-xl border border-[var(--border)] bg-[var(--card)] p-4 shadow-[var(--elevation-sm)] sm:p-5"
          >
            <div className="flex flex-wrap items-start justify-between gap-4">
              <div className="min-w-0 flex-1 space-y-2">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="inline-flex size-7 items-center justify-center rounded-lg bg-[var(--primary-soft)] text-[var(--primary-text)]">
                    <BookOpen className="size-4" aria-hidden="true" />
                  </span>
                  <h2 className="text-[16px] font-semibold tracking-[-0.01em] text-[var(--foreground)]">
                    纯图片业务网关接入指南
                  </h2>
                  <Badge variant="neutral">只读文档</Badge>
                  <Badge variant="info">3 条 /v1 接口</Badge>
                  <Badge variant="primary">3 渠道 · 4 线路</Badge>
                </div>
                <p className="text-[13px] leading-relaxed text-[var(--muted-foreground)]">
                  本页完整说明 JoveMage 对外开放的 3 条 OpenAI 兼容图片业务接口、私有媒体读取与错误幂等契约。页面严格只读，不提供在线试调台、不发起任何业务出站请求，所有示例均固定使用{' '}
                  <code className="font-mono-tech text-[12px] text-[var(--foreground)]">
                    {API_KEY_PLACEHOLDER}
                  </code>{' '}
                  占位符，不包含任何真实密钥或管理端{' '}
                  <code className="font-mono-tech text-[12px] text-[var(--foreground)]">
                    /api/*
                  </code>{' '}
                  接口文档。
                </p>
              </div>
            </div>

            <div className="mt-4 flex flex-wrap items-center gap-2 border-t border-[var(--border)]/80 pt-3.5">
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={!onNavigateToKeys}
                onClick={() => onNavigateToKeys?.()}
              >
                <KeyRound className="size-3.5" aria-hidden="true" />
                <span>管理 API 密钥</span>
                <ArrowRight className="size-3.5" aria-hidden="true" />
              </Button>
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={!onNavigateToBasicSettings}
                onClick={() => onNavigateToBasicSettings?.()}
              >
                <Globe className="size-3.5" aria-hidden="true" />
                <span>配置对外地址</span>
                <ArrowRight className="size-3.5" aria-hidden="true" />
              </Button>
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={!onNavigateToChatGptSettings}
                onClick={() => onNavigateToChatGptSettings?.()}
              >
                <SlidersHorizontal className="size-3.5" aria-hidden="true" />
                <span>修改 ChatGPT 模型名</span>
                <ArrowRight className="size-3.5" aria-hidden="true" />
              </Button>
            </div>
          </section>

          {/* 窄屏 / 中屏紧凑章节跳转条（< xl 显示，自动换行零横向溢出） */}
          <nav
            aria-label="文档章节快速跳转"
            className="min-w-0 rounded-xl border border-[var(--border)] bg-[var(--card)]/90 px-3.5 py-2.5 xl:hidden"
          >
            <div className="flex flex-wrap items-center gap-1.5">
              {DOC_TOC_ITEMS.map((item) => {
                const isActive = activeSection === item.id
                return (
                  <a
                    key={item.id}
                    href={`#${item.id}`}
                    onClick={(event) => handleJumpSection(event, item.id)}
                    aria-current={isActive ? 'location' : undefined}
                    className={cn(
                      'inline-flex h-7 items-center rounded-md px-2.5 text-[12px] font-medium transition-colors',
                      isActive
                        ? 'bg-[var(--primary-soft)] text-[var(--primary-text)]'
                        : 'text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
                    )}
                  >
                    {item.shortTitle}
                  </a>
                )
              })}
            </div>
          </nav>

          {/* 只读降级温和提示条 */}
          {effectiveDegradedReasons.length > 0 && (
            <div
              role="status"
              data-testid="docs-degraded-banner"
              className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-[var(--status-info-border)] bg-[var(--status-info-bg)]/60 px-4 py-3 text-[12.5px] text-[var(--foreground)]"
            >
              <div className="flex min-w-0 flex-1 items-start gap-2.5">
                <Info
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-info)]"
                  aria-hidden="true"
                />
                <div className="min-w-0 space-y-0.5">
                  <p className="font-medium text-[var(--foreground)]">
                    部分实时元信息未加载，当前已降级展示默认参考文档
                  </p>
                  <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                    {effectiveDegradedReasons.join('；')}。文档阅读与示例复制不受影响。
                  </p>
                </div>
              </div>
              <Button
                type="button"
                variant="outline"
                size="xs"
                disabled={effectiveIsLoadingMeta}
                onClick={() => {
                  setIsLoadingMeta(true)
                  setReloadTick((prev) => prev + 1)
                }}
              >
                <RefreshCw
                  className={cn(
                    'size-3',
                    effectiveIsLoadingMeta && 'animate-spin',
                  )}
                  aria-hidden="true"
                />
                <span>重新读取</span>
              </Button>
            </div>
          )}

          {/* 配置值包含危险字符时的安全回退告警 */}
          {safetyWarnings.length > 0 && (
            <div
              role="alert"
              data-testid="docs-safety-warning"
              className="flex items-start gap-2.5 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-4 py-3 text-[12.5px] text-[var(--foreground)]"
            >
              <AlertTriangle
                className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                aria-hidden="true"
              />
              <div className="min-w-0 space-y-1">
                <p className="font-semibold text-[var(--status-limited)]">
                  已拦截不安全配置值并自动回退为安全占位符
                </p>
                <ul className="list-disc space-y-0.5 pl-4 text-[12px] leading-relaxed text-[var(--foreground)]">
                  {safetyWarnings.map((warning) => (
                    <li key={warning}>{warning}</li>
                  ))}
                </ul>
              </div>
            </div>
          )}

          {/* ==================== 章节 1：地址、鉴权隔离与三渠道模型目录 ==================== */}
          <DocsSectionCard
            id="overview"
            order="01"
            title="接入地址、鉴权隔离与三渠道模型目录"
            subtitle="确认业务根地址、独立应用 API Key 鉴权边界与当前生效的 3 渠道 / 4 线路纯图片模型清单。"
          >
            {/* 接入地址与占位说明 */}
            <div className="min-w-0 divide-y divide-[var(--border)]/75">
              <CopyableValueRow
                id="base-url"
                label="对外业务根地址"
                value={examples.baseUrl.effectiveBaseUrl}
                valueTestId="docs-effective-base-url"
                badge={
                  examples.baseUrl.source === 'configured' ? (
                    <Badge variant="normal">已配置</Badge>
                  ) : (
                    <Badge variant="neutral">安全占位</Badge>
                  )
                }
                description={
                  examples.baseUrl.source === 'configured'
                    ? '来自「基础配置 → 图片访问地址（base_url）」，业务 /v1/* 始终挂载于服务根路径，不附带管理台静态前缀；私有图片返回链接优先使用存储配置中的 image_storage.public_base_url，未配置时回退 base_url。'
                    : `未确认公网 base_url 时默认占位 ${BASE_URL_PLACEHOLDER}；业务 /v1/* 固定挂载于服务根路径，不会附加管理台静态路由前缀（如 /jovemage）；私有图片链接优先级为 image_storage.public_base_url > base_url。`
                }
                copiedId={copiedId}
                onCopy={(id, val, label) => void handleCopy(id, val, label)}
              />

              {examples.baseUrl.source !== 'configured' &&
                examples.baseUrl.browserOriginReference && (
                  <div
                    data-testid="docs-browser-origin-reference"
                    className="py-3.5"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-dashed border-[var(--border-strong)] bg-[var(--muted)]/35 px-3.5 py-2.5 text-[12px]">
                      <div className="min-w-0 space-y-0.5">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="font-medium text-[var(--foreground)]">
                            当前浏览器访问源（仅作本机参考）
                          </span>
                          <Badge variant="neutral">未拼入示例</Badge>
                        </div>
                        <p className="text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
                          业务接口固定位于根路径{' '}
                          <code className="font-mono-tech text-[var(--foreground)]">
                            /v1/*
                          </code>
                          ，不会继承管理台子路径前缀（如{' '}
                          <code className="font-mono-tech text-[var(--foreground)]">
                            /jovemage
                          </code>
                          ）；部署在反向代理后请到「基础配置」填写公网{' '}
                          <code className="font-mono-tech text-[var(--foreground)]">
                            base_url
                          </code>
                          。
                        </p>
                      </div>
                      <code className="max-w-full overflow-x-auto rounded bg-[var(--card)] px-2.5 py-1 font-mono-tech text-[12px] text-[var(--foreground)]">
                        {examples.baseUrl.browserOriginReference}
                      </code>
                    </div>
                  </div>
                )}

              <CopyableValueRow
                id="openai-base-url"
                label="OpenAI SDK Base URL"
                value={examples.baseUrl.openAiBaseUrl}
                valueTestId="docs-openai-base-url"
                description="填入兼容 OpenAI Images API 的 SDK 或客户端作为 base_url。"
                copiedId={copiedId}
                onCopy={(id, val, label) => void handleCopy(id, val, label)}
              />

              <CopyableValueRow
                id="auth-header"
                label="鉴权请求头模板"
                value={examples.authHeaderTemplate}
                valueTestId="docs-auth-header"
                description="在「API 密钥」页面创建无角色独立应用密钥后替换占位符传入。"
                copiedId={copiedId}
                onCopy={(id, val, label) => void handleCopy(id, val, label)}
              />
            </div>

            {/* 严格身份隔离与 IP/CIDR 访问控制 */}
            <div className="rounded-lg border border-[var(--border)] bg-[var(--canvas)] p-3.5 sm:p-4">
              <div className="flex items-center gap-2 text-[13px] font-semibold text-[var(--foreground)]">
                <ShieldCheck
                  className="size-4 shrink-0 text-[var(--primary-text)]"
                  aria-hidden="true"
                />
                <span>严格身份隔离与双层 IP/CIDR 访问控制</span>
              </div>
              <ul className="mt-2 list-disc space-y-1.5 pl-4 text-[12.5px] leading-relaxed text-[var(--muted-foreground)]">
                <li>
                  <strong className="font-medium text-[var(--foreground)]">
                    管理员会话与业务 API 彻底隔离：
                  </strong>
                  管理台单管理员{' '}
                  <code className="font-mono-tech text-[var(--foreground)]">
                    HttpOnly
                  </code>{' '}
                  Cookie 不可调用任何{' '}
                  <code className="font-mono-tech text-[var(--foreground)]">
                    /v1/*
                  </code>{' '}
                  业务接口（缺失或无效 Bearer 一律返回{' '}
                  <code className="font-mono-tech text-[var(--foreground)]">
                    401
                  </code>
                  ）。
                </li>
                <li>
                  <strong className="font-medium text-[var(--foreground)]">
                    应用密钥最小权限：
                  </strong>
                  应用 API Key 仅能调用 3 条{' '}
                  <code className="font-mono-tech text-[var(--foreground)]">
                    /v1/*
                  </code>{' '}
                  图片业务接口及读取自身产出的{' '}
                  <code className="font-mono-tech text-[var(--foreground)]">
                    /images/*
                  </code>{' '}
                  与{' '}
                  <code className="font-mono-tech text-[var(--foreground)]">
                    /image-thumbnails/*
                  </code>
                  ，绝不可登录管理台或访问{' '}
                  <code className="font-mono-tech text-[var(--foreground)]">
                    /api/*
                  </code>
                  。
                </li>
                <li>
                  <strong className="font-medium text-[var(--foreground)]">
                    全局 + 单密钥 IP/CIDR 策略：
                  </strong>
                  所有业务请求与私图读取均先执行「系统设置 → 访问控制」全局策略与单密钥 IPv4/IPv6/CIDR 规则校验，未放行时返回{' '}
                  <code className="font-mono-tech text-[var(--foreground)]">
                    403 ip_not_allowed
                  </code>
                  。
                </li>
              </ul>
            </div>

            {/* 三渠道 / 四线路模型目录 */}
            <div className="space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <h3 className="text-[13.5px] font-semibold text-[var(--foreground)]">
                    三渠道 / 四线路图片模型目录（默认 17 款）
                  </h3>
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    点击任意模型标签即可复制模型 ID；ChatGPT 模型名随「渠道设置 → ChatGPT」热配置实时更新。
                  </p>
                </div>
                <Badge
                  variant="neutral"
                  className="max-w-full min-w-0 shrink"
                >
                  <span className="shrink-0">当前 ChatGPT 模型：</span>
                  <span
                    data-testid="docs-active-chatgpt-model"
                    title={examples.chatGptModel.model}
                    className="min-w-0 max-w-[200px] truncate font-mono-tech sm:max-w-[280px]"
                  >
                    {examples.chatGptModel.model}
                  </span>
                </Badge>
              </div>

              <div className="space-y-3">
                {channelDirectory.map((channel) => (
                  <article
                    key={channel.channelId}
                    data-testid={`docs-channel-${channel.channelId}`}
                    className="min-w-0 rounded-lg border border-[var(--border)] bg-[var(--canvas)] p-3.5 sm:p-4"
                  >
                    <div className="flex flex-wrap items-start justify-between gap-2">
                      <div className="min-w-0 space-y-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <h4 className="text-[13.5px] font-semibold text-[var(--foreground)]">
                            {channel.name}
                          </h4>
                          <Badge variant="normal">文生图</Badge>
                          {channel.supportsEdit ? (
                            <Badge variant="primary">支持参考图编辑</Badge>
                          ) : (
                            <Badge variant="limited">不支持编辑（400）</Badge>
                          )}
                        </div>
                        <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                          {channel.subtitle}
                        </p>
                      </div>

                      {/* 线路实时状态 */}
                      <div className="flex flex-wrap items-center gap-1.5">
                        {channel.lines.map((line) => {
                          const statusBadge = formatLineStatusBadge(line.status)
                          return (
                            <div
                              key={`${line.channelId}:${line.lineId}`}
                              data-testid={`docs-line-${line.channelId}-${line.lineId}`}
                              className="inline-flex items-center gap-1.5 rounded-md border border-[var(--border)] bg-[var(--card)] px-2 py-1 text-[11.5px]"
                            >
                              <span className="font-medium text-[var(--foreground)]">
                                {line.lineLabel}
                              </span>
                              <Badge variant={statusBadge.variant}>
                                {statusBadge.label}
                              </Badge>
                              {line.availableAccounts !== null &&
                                line.configuredAccounts !== null && (
                                  <span className="num-tabular text-[11px] text-[var(--muted-foreground)]">
                                    可用 {line.availableAccounts}/{line.configuredAccounts}
                                  </span>
                                )}
                            </div>
                          )
                        })}
                      </div>
                    </div>

                    <div className="mt-3 flex flex-wrap gap-1.5 border-t border-[var(--border)]/70 pt-3">
                      {channel.models.map((modelId) => {
                        const chipId = `model-${channel.channelId}-${modelId}`
                        const isCopied = copiedId === chipId
                        return (
                          <button
                            key={modelId}
                            type="button"
                            onClick={() =>
                              void handleCopy(chipId, modelId, `模型名 ${modelId}`)
                            }
                            aria-label={`复制模型名 ${modelId}`}
                            title={modelId}
                            className="inline-flex max-w-full min-w-0 items-center gap-1.5 rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 py-1 font-mono-tech text-[12px] text-[var(--foreground)] transition-colors hover:border-[var(--border-strong)] hover:bg-[var(--elevated)] focus-visible:outline-2 focus-visible:outline-[var(--focus-ring)]"
                          >
                            <span className="min-w-0 truncate">{modelId}</span>
                            {isCopied ? (
                              <Check
                                className="size-3 shrink-0 text-[var(--status-normal)]"
                                aria-hidden="true"
                              />
                            ) : (
                              <Copy
                                className="size-3 shrink-0 text-[var(--muted-foreground)]"
                                aria-hidden="true"
                              />
                            )}
                          </button>
                        )
                      })}
                    </div>
                  </article>
                ))}
              </div>

              <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                <strong className="font-medium text-[var(--foreground)]">
                  严格模型解析无默认回落：
                </strong>
                任何未登记模型、非图片模型或已彻底移除的 4 个历史渠道（
                {DELETED_CHANNEL_IDS.map((id, idx) => (
                  <React.Fragment key={id}>
                    {idx > 0 && ' / '}
                    <code className="font-mono-tech text-[var(--foreground)]">
                      {id}
                    </code>
                  </React.Fragment>
                ))}
                ）均在选号前直接返回{' '}
                <code className="font-mono-tech text-[var(--foreground)]">
                  400 unknown_model
                </code>
                ，绝不回落至 ChatGPT；旧聊天/视频路由（如{' '}
                <code className="font-mono-tech text-[var(--foreground)]">
                  /v1/chat/completions
                </code>
                ）统一返回 JSON 404。
              </p>
            </div>
          </DocsSectionCard>

          {/* ==================== 章节 2：GET /v1/models ==================== */}
          <DocsSectionCard
            id="models"
            order="02"
            title="获取模型列表"
            subtitle="按当前应用 API Key 授权范围与实时渠道可用性，列出可调用的纯图片模型清单。"
            badges={
              <>
                <Badge variant="info">GET</Badge>
                <Badge variant="neutral">HEAD</Badge>
                <code className="font-mono-tech text-[12.5px] font-semibold text-[var(--foreground)]">
                  /v1/models
                </code>
              </>
            }
          >
            <ul className="list-disc space-y-1.5 pl-4 text-[12.5px] leading-relaxed text-[var(--muted-foreground)]">
              <li>
                支持{' '}
                <code className="font-mono-tech text-[var(--foreground)]">
                  GET
                </code>{' '}
                与{' '}
                <code className="font-mono-tech text-[var(--foreground)]">
                  HEAD
                </code>
                （
                <code className="font-mono-tech text-[var(--foreground)]">
                  HEAD
                </code>{' '}
                不返回响应体），宽容单尾斜杠{' '}
                <code className="font-mono-tech text-[var(--foreground)]">
                  /v1/models/
                </code>{' '}
                且无重定向，支持无 Cookie CORS 跨域访问。
              </li>
              <li>
                返回结果按当前 API Key 的{' '}
                <code className="font-mono-tech text-[var(--foreground)]">
                  allowed_channels
                </code>{' '}
                与 ChatGPT{' '}
                <code className="font-mono-tech text-[var(--foreground)]">
                  allowed_routes
                </code>
                （自动分流 / 仅 Web / 仅 Codex）及已启用且存在可用账号的渠道动态过滤。
              </li>
            </ul>

            <div className="min-w-0 space-y-3">
              <CodeSnippetBlock
                id="curl-models"
                title="cURL 请求示例"
                languageLabel="bash"
                code={examples.modelsCurl}
                copiedId={copiedId}
                onCopy={(id, val, label) => void handleCopy(id, val, label)}
                testId="docs-curl-models"
              />
              <CodeSnippetBlock
                id="resp-models"
                title="典型 200 JSON 响应"
                languageLabel="json"
                code={examples.modelsResponseJson}
                copiedId={copiedId}
                onCopy={(id, val, label) => void handleCopy(id, val, label)}
                testId="docs-resp-models"
              />
            </div>
          </DocsSectionCard>

          {/* ==================== 章节 3：POST /v1/images/generations ==================== */}
          <DocsSectionCard
            id="generations"
            order="03"
            title="文生图（图片生成）"
            subtitle="OpenAI 兼容同步文生图接口，适用于 ChatGPT（Web / Codex）、Vivify 与 igly 全部三个渠道。"
            badges={
              <>
                <Badge variant="normal">POST</Badge>
                <code className="font-mono-tech text-[12.5px] font-semibold text-[var(--foreground)]">
                  /v1/images/generations
                </code>
                <Badge variant="neutral">仅 JSON · ≤ 256 KiB</Badge>
              </>
            }
          >
            {/* 显式请求体与字段限制 */}
            <div className="rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/70 px-3.5 py-2.5 text-[12.5px] leading-relaxed text-[var(--foreground)]">
              <strong className="font-semibold text-[var(--status-limited)]">
                入参边界约束：
              </strong>
              仅接受{' '}
              <code className="font-mono-tech">application/json</code>，请求体上限{' '}
              <strong className="num-tabular font-semibold">256 KiB</strong>。发送{' '}
              <code className="font-mono-tech">multipart/*</code> 或携带{' '}
              <code className="font-mono-tech">
                image / images / image[] / mask / reference_images / input_images
              </code>{' '}
              字段将直接返回{' '}
              <code className="font-mono-tech font-semibold">
                400 unsupported_operation
              </code>{' '}
              且 <strong>0 选号、0 出站</strong>（如需参考图请调用{' '}
              <code className="font-mono-tech">POST /v1/images/edits</code>）。
            </div>

            {/* 完整参数表 */}
            <div className="console-scroll min-w-0 overflow-x-auto rounded-lg border border-[var(--border)]">
              <table className="w-full min-w-[580px] border-collapse text-left text-[12.5px]">
                <thead>
                  <tr className="border-b border-[var(--border)] bg-[var(--muted)]/55 text-[12px] text-[var(--muted-foreground)]">
                    <th className="px-3.5 py-2.5 font-medium">参数 / 请求头</th>
                    <th className="px-3.5 py-2.5 font-medium">类型</th>
                    <th className="px-3.5 py-2.5 font-medium">必填 / 默认</th>
                    <th className="px-3.5 py-2.5 font-medium">校验规则与说明</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--border)]/75 bg-[var(--card)]">
                  <tr>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--foreground)]">
                      model
                    </td>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--muted-foreground)]">
                      string
                    </td>
                    <td className="px-3.5 py-2.5">
                      <Badge variant="primary">必填</Badge>
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      严格匹配当前已启用且获密钥授权的图片模型，无默认回落；未知模型或已删四渠道（
                      <code className="font-mono-tech text-[var(--foreground)]">
                        firefly / gptimage2 / elss / tokshub
                      </code>
                      ）返回{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        400 unknown_model
                      </code>
                      。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--foreground)]">
                      prompt
                    </td>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--muted-foreground)]">
                      string
                    </td>
                    <td className="px-3.5 py-2.5">
                      <Badge variant="primary">必填</Badge>
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      合法 UTF-8 非空提示词，最大长度{' '}
                      <span className="num-tabular font-medium text-[var(--foreground)]">
                        32 KiB
                      </span>
                      （32,768 字节）。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--foreground)]">
                      n
                    </td>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--muted-foreground)]">
                      integer
                    </td>
                    <td className="px-3.5 py-2.5 text-[var(--muted-foreground)]">
                      可选 · 默认 <code className="font-mono-tech text-[var(--foreground)]">1</code>
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      单次生成图片张数，取值整数范围{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        1..4
                      </code>
                      。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--foreground)]">
                      size
                    </td>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--muted-foreground)]">
                      string
                    </td>
                    <td className="px-3.5 py-2.5 text-[var(--muted-foreground)]">
                      可选
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      期望分辨率或画幅（如{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        1024x1024
                      </code>
                      ），最大长度{' '}
                      <span className="num-tabular font-medium text-[var(--foreground)]">
                        64 B
                      </span>
                      。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--foreground)]">
                      quality
                    </td>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--muted-foreground)]">
                      string
                    </td>
                    <td className="px-3.5 py-2.5 text-[var(--muted-foreground)]">
                      可选
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      画质或分辨率档位（如{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        standard / high / 2K
                      </code>
                      ），最大长度{' '}
                      <span className="num-tabular font-medium text-[var(--foreground)]">
                        64 B
                      </span>
                      。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--foreground)]">
                      response_format
                    </td>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--muted-foreground)]">
                      string
                    </td>
                    <td className="px-3.5 py-2.5 text-[var(--muted-foreground)]">
                      可选 · 默认{' '}
                      <code className="font-mono-tech font-semibold text-[var(--foreground)]">
                        b64_json
                      </code>
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      默认返回内联 Base64（
                      <code className="font-mono-tech text-[var(--foreground)]">
                        b64_json
                      </code>
                      ）；指定{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        url
                      </code>{' '}
                      时返回需由同一把 API Key 读取的私有图片链接（域名优先级为{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        image_storage.public_base_url &gt; base_url
                      </code>
                      ）。当上游提供修订提示词时，响应项还可能附带可选{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        revised_prompt
                      </code>{' '}
                      字段。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--foreground)]">
                      Idempotency-Key
                      <span className="ml-1.5 rounded bg-[var(--muted)] px-1 py-0.5 text-[10.5px] text-[var(--muted-foreground)]">
                        Header
                      </span>
                    </td>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--muted-foreground)]">
                      string
                    </td>
                    <td className="px-3.5 py-2.5 text-[var(--muted-foreground)]">
                      可选
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      按 API Key 隔离的幂等键：同请求指纹重放已完成结果，异载荷复用返回{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        409 idempotency_conflict
                      </code>
                      。
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>

            {/* 分段切换示例 */}
            <div className="min-w-0 space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-[12.5px] font-medium text-[var(--foreground)]">
                  响应格式调用示例
                </span>
                <SegmentedControl
                  value={generationMode}
                  onValueChange={setGenerationMode}
                  options={GENERATION_MODE_OPTIONS}
                  ariaLabel="文生图示例返回格式切换"
                  size="xs"
                />
              </div>

              {generationMode === 'b64_json' ? (
                <div className="min-w-0 space-y-3">
                  <CodeSnippetBlock
                    id="curl-gen-b64"
                    title="文生图 cURL（默认 b64_json）"
                    languageLabel="bash"
                    code={examples.generationB64Curl}
                    copiedId={copiedId}
                    onCopy={(id, val, label) => void handleCopy(id, val, label)}
                    testId="docs-curl-generation-b64"
                  />
                  <CodeSnippetBlock
                    id="resp-gen-b64"
                    title="200 响应样例（b64_json）"
                    languageLabel="json"
                    code={examples.generationB64ResponseJson}
                    copiedId={copiedId}
                    onCopy={(id, val, label) => void handleCopy(id, val, label)}
                  />
                </div>
              ) : (
                <div className="min-w-0 space-y-3">
                  <CodeSnippetBlock
                    id="curl-gen-url"
                    title="文生图 cURL（返回私有 url）"
                    languageLabel="bash"
                    code={examples.generationUrlCurl}
                    copiedId={copiedId}
                    onCopy={(id, val, label) => void handleCopy(id, val, label)}
                    testId="docs-curl-generation-url"
                  />
                  <CodeSnippetBlock
                    id="resp-gen-url"
                    title="200 响应样例（私有 url）"
                    languageLabel="json"
                    code={examples.generationUrlResponseJson}
                    copiedId={copiedId}
                    onCopy={(id, val, label) => void handleCopy(id, val, label)}
                  />
                </div>
              )}
            </div>
          </DocsSectionCard>

          {/* ==================== 章节 4：POST /v1/images/edits ==================== */}
          <DocsSectionCard
            id="edits"
            order="04"
            title="参考图编辑（图生图）"
            subtitle="支持多参考图输入与可选本地 PNG Alpha 蒙版合成，支持 multipart/form-data 与 JSON Base64 两种提交方式。"
            badges={
              <>
                <Badge variant="normal">POST</Badge>
                <code className="font-mono-tech text-[12.5px] font-semibold text-[var(--foreground)]">
                  /v1/images/edits
                </code>
                <Badge variant="primary">仅 ChatGPT</Badge>
                <Badge variant="neutral">≤ 36 MiB</Badge>
              </>
            }
          >
            {/* 渠道能力醒目提示 */}
            <div className="flex items-start gap-2.5 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-3 text-[12.5px] leading-relaxed text-[var(--foreground)]">
              <ShieldAlert
                className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                aria-hidden="true"
              />
              <div className="min-w-0 space-y-1">
                <p className="font-semibold text-[var(--status-abnormal)]">
                  仅 ChatGPT（Web / Codex 双线路）支持参考图编辑
                </p>
                <p className="text-[12px] text-[var(--foreground)]">
                  Vivify 与 igly 仅支持文生图；对其模型调用{' '}
                  <code className="font-mono-tech">/v1/images/edits</code>{' '}
                  会在选号前直接返回{' '}
                  <code className="font-mono-tech font-semibold">
                    400 unsupported_operation
                  </code>
                  （<strong>0 选号、0 出站</strong>，绝不静默降级为文生图）。ChatGPT Codex 线路内嵌参考图豁免网页上传冷却。
                </p>
              </div>
            </div>

            {/* 完整参数与二进制约束表 */}
            <div className="console-scroll min-w-0 overflow-x-auto rounded-lg border border-[var(--border)]">
              <table className="w-full min-w-[600px] border-collapse text-left text-[12.5px]">
                <thead>
                  <tr className="border-b border-[var(--border)] bg-[var(--muted)]/55 text-[12px] text-[var(--muted-foreground)]">
                    <th className="px-3.5 py-2.5 font-medium">约束项 / 字段</th>
                    <th className="px-3.5 py-2.5 font-medium">限制与默认值</th>
                    <th className="px-3.5 py-2.5 font-medium">详细说明</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--border)]/75 bg-[var(--card)]">
                  <tr>
                    <td className="px-3.5 py-2.5 font-medium text-[var(--foreground)]">
                      请求编码与总上限
                    </td>
                    <td className="num-tabular px-3.5 py-2.5 font-mono-tech text-[var(--foreground)]">
                      ≤ 36 MiB
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      支持{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        multipart/form-data
                      </code>{' '}
                      或{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        application/json
                      </code>
                      ，总请求体上限 36 MiB（兼容 25 MiB 原图经 Base64 / Multipart 封装）。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--foreground)]">
                      image / image[] / images / reference_images / input_images
                    </td>
                    <td className="num-tabular px-3.5 py-2.5 text-[var(--foreground)]">
                      <Badge variant="primary">必填 · 1–16 张</Badge>
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      至少提供 1 张、至多{' '}
                      <strong className="text-[var(--foreground)]">16 张</strong>
                      参考图（缺图返回{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        400 missing_image
                      </code>
                      ）；multipart 支持文件上传或内联 Base64，JSON 支持单字符串或字符串数组。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5 font-medium text-[var(--foreground)]">
                      图像体积、格式与像素上限
                    </td>
                    <td className="num-tabular px-3.5 py-2.5 text-[var(--foreground)]">
                      单张 ≤ 10 MiB · 合计 ≤ 25 MiB
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      全部参考图 + 蒙版总原始字节 ≤{' '}
                      <strong className="text-[var(--foreground)]">25 MiB</strong>
                      ；经真实头解码仅接受{' '}
                      <strong className="text-[var(--foreground)]">
                        PNG / JPEG / GIF / WEBP
                      </strong>
                      ，单边 ≤{' '}
                      <strong className="num-tabular text-[var(--foreground)]">
                        8192 px
                      </strong>
                      ，单张总像素 ≤{' '}
                      <strong className="num-tabular text-[var(--foreground)]">
                        36,000,000
                      </strong>
                      （防解压炸弹）。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5 font-medium text-[var(--foreground)]">
                      远程图片 URL 限制
                    </td>
                    <td className="px-3.5 py-2.5">
                      <Badge variant="abnormal">严格拒绝</Badge>
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      严禁在参考图或蒙版字段传入{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        http://
                      </code>{' '}
                      或{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        https://
                      </code>{' '}
                      远程图片 URL，网关直接返回{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        400 invalid_image
                      </code>
                      （不发起任何 SSRF 拉图请求）。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--foreground)]">
                      mask
                    </td>
                    <td className="px-3.5 py-2.5 text-[var(--muted-foreground)]">
                      可选 · 至多 1 张
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      ChatGPT 本地 PNG Alpha 蒙版合成，透明区域标示待重绘范围，像素宽高须与首张参考图一致（失配返回{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        400 invalid_image
                      </code>
                      ）。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5 font-mono-tech text-[var(--foreground)]">
                      model / prompt / n / size / quality / response_format
                    </td>
                    <td className="px-3.5 py-2.5 text-[var(--muted-foreground)]">
                      n: <code className="font-mono-tech text-[var(--foreground)]">1..4</code>（默认 1）·{' '}
                      <code className="font-mono-tech font-semibold text-[var(--foreground)]">
                        b64_json
                      </code>
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      <code className="font-mono-tech text-[var(--foreground)]">
                        model
                      </code>{' '}
                      须为当前 ChatGPT 模型（
                      <code className="font-mono-tech text-[var(--foreground)]">
                        {examples.chatGptModel.model}
                      </code>
                      ）；<code className="font-mono-tech text-[var(--foreground)]">prompt</code>{' '}
                      必填且 ≤ 32 KiB；{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        response_format
                      </code>{' '}
                      默认{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        b64_json
                      </code>
                      ，亦支持{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        url
                      </code>
                      ；同样支持{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        Idempotency-Key
                      </code>{' '}
                      请求头；当上游返回修订描述时响应项可能附带可选{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        revised_prompt
                      </code>
                      。
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>

            {/* 分段切换示例 */}
            <div className="min-w-0 space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-[12.5px] font-medium text-[var(--foreground)]">
                  编辑请求提交格式示例
                </span>
                <SegmentedControl
                  value={editMode}
                  onValueChange={setEditMode}
                  options={EDIT_MODE_OPTIONS}
                  ariaLabel="参考图编辑示例提交格式切换"
                  size="xs"
                />
              </div>

              {editMode === 'multipart' ? (
                <CodeSnippetBlock
                  id="curl-edit-multipart"
                  title="参考图编辑 cURL（Multipart 多图 + 蒙版）"
                  languageLabel="bash"
                  code={examples.editMultipartCurl}
                  copiedId={copiedId}
                  onCopy={(id, val, label) => void handleCopy(id, val, label)}
                  testId="docs-curl-edit-multipart"
                />
              ) : (
                <div className="min-w-0 space-y-3">
                  <CodeSnippetBlock
                    id="curl-edit-json"
                    title="参考图编辑 cURL（JSON Base64 / Data URL）"
                    languageLabel="bash"
                    code={examples.editJsonCurl}
                    copiedId={copiedId}
                    onCopy={(id, val, label) => void handleCopy(id, val, label)}
                    testId="docs-curl-edit-json"
                  />
                  <CodeSnippetBlock
                    id="resp-edit-json"
                    title="200 响应样例（私有 url）"
                    languageLabel="json"
                    code={examples.editResponseJson}
                    copiedId={copiedId}
                    onCopy={(id, val, label) => void handleCopy(id, val, label)}
                  />
                </div>
              )}
            </div>
          </DocsSectionCard>

          {/* ==================== 章节 5：私有图片与缩略图读取 ==================== */}
          <DocsSectionCard
            id="media"
            order="05"
            title="私有图片与缩略图读取"
            subtitle="当 response_format=&quot;url&quot; 时，产出的图片链接受同密钥归属与 IP 策略保护，不会公开暴露底层目录或 WebDAV 节点。"
            badges={
              <>
                <Badge variant="info">GET</Badge>
                <Badge variant="neutral">HEAD</Badge>
                <code className="font-mono-tech text-[12px] font-semibold text-[var(--foreground)]">
                  /images/*
                </code>
                <code className="font-mono-tech text-[12px] font-semibold text-[var(--foreground)]">
                  /image-thumbnails/*
                </code>
              </>
            }
          >
            <ul className="list-disc space-y-1.5 pl-4 text-[12.5px] leading-relaxed text-[var(--muted-foreground)]">
              <li>
                <strong className="font-medium text-[var(--foreground)]">
                  同密钥严格归属：
                </strong>
                必须携带<strong>产出该图片的同一把应用 API Key</strong>（
                <code className="font-mono-tech text-[var(--foreground)]">
                  Authorization: Bearer {API_KEY_PLACEHOLDER}
                </code>
                ）发起读取；支持无 Cookie CORS 跨域请求。
              </li>
              <li>
                <strong className="font-medium text-[var(--foreground)]">
                  跨源绝不接受管理员 Cookie：
                </strong>
                来自跨源页面的请求禁止借用管理员会话 Cookie 嵌图；所有外部 API Key 读取同样受全局与单密钥 IP/CIDR 访问控制保护。
              </li>
              <li>
                <strong className="font-medium text-[var(--foreground)]">
                  错误信封与 /v1 区分：
                </strong>
                <code className="font-mono-tech text-[var(--foreground)]">
                  /images/*
                </code>{' '}
                与{' '}
                <code className="font-mono-tech text-[var(--foreground)]">
                  /image-thumbnails/*
                </code>{' '}
                的错误响应采用{' '}
                <code className="font-mono-tech text-[var(--foreground)]">
                  {'{"detail": ...}'}
                </code>{' '}
                信封（如{' '}
                <code className="font-mono-tech text-[var(--foreground)]">
                  {'{"detail": {"error": "...", "code": "image_unavailable"}}'}
                </code>
                ），不同于{' '}
                <code className="font-mono-tech text-[var(--foreground)]">
                  /v1/*
                </code>{' '}
                的 OpenAI{' '}
                <code className="font-mono-tech text-[var(--foreground)]">
                  {'{"error": ...}'}
                </code>{' '}
                信封。
              </li>
            </ul>

            <div className="console-scroll min-w-0 overflow-x-auto rounded-lg border border-[var(--border)]">
              <table className="w-full min-w-[540px] border-collapse text-left text-[12.5px]">
                <thead>
                  <tr className="border-b border-[var(--border)] bg-[var(--muted)]/55 text-[12px] text-[var(--muted-foreground)]">
                    <th className="px-3.5 py-2.5 font-medium">HTTP 状态码</th>
                    <th className="px-3.5 py-2.5 font-medium">场景与安全语义</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--border)]/75 bg-[var(--card)]">
                  <tr>
                    <td className="px-3.5 py-2.5">
                      <Badge variant="normal">200 OK</Badge>
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      归属校验通过，流式返回原图（本地正式原图 → 私有暂存 → 绑定远端 WebDAV）或按需生成的受控缩略图。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5">
                      <Badge variant="abnormal">401 Unauthorized</Badge>
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      缺少 Bearer 凭据，或提供的应用 API Key 无效、已停用或已轮换。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5">
                      <Badge variant="abnormal">403 Forbidden</Badge>
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      请求来源 IP 未通过全局或该密钥的 IP/CIDR 访问策略（
                      <code className="font-mono-tech text-[var(--foreground)]">
                        ip_not_allowed
                      </code>
                      ）。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5">
                      <Badge variant="limited">404 Not Found</Badge>
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      非产出该图的其他 API Key 越权读取、空路径、含编码分隔符（
                      <code className="font-mono-tech text-[var(--foreground)]">
                        %2f / %5c
                      </code>
                      ）、路径穿越或非图片扩展名；统一返回 404 且零 WebDAV 信息泄露。
                    </td>
                  </tr>
                  <tr>
                    <td className="px-3.5 py-2.5">
                      <Badge variant="abnormal">503 Service Unavailable</Badge>
                    </td>
                    <td className="px-3.5 py-2.5 leading-relaxed text-[var(--muted-foreground)]">
                      图片原文件缺失、远端副本不可达或媒体存储暂不可用（错误码{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        image_unavailable
                      </code>
                      ）。
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>

            <div className="min-w-0 space-y-3">
              <CodeSnippetBlock
                id="curl-media-original"
                title="读取受保护原图（GET /images/*）"
                languageLabel="bash"
                code={examples.mediaOriginalCurl}
                copiedId={copiedId}
                onCopy={(id, val, label) => void handleCopy(id, val, label)}
                testId="docs-curl-media-original"
              />
              <CodeSnippetBlock
                id="curl-media-thumbnail"
                title="读取受保护缩略图（GET /image-thumbnails/*）"
                languageLabel="bash"
                code={examples.mediaThumbnailCurl}
                copiedId={copiedId}
                onCopy={(id, val, label) => void handleCopy(id, val, label)}
                testId="docs-curl-media-thumbnail"
              />
            </div>
          </DocsSectionCard>

          {/* ==================== 章节 6：错误信封、幂等与运维安全边界 ==================== */}
          <DocsSectionCard
            id="errors"
            order="06"
            title="错误信封、幂等与运维安全边界"
            subtitle="所有 /v1 图片业务错误均返回 OpenAI 兼容错误信封；超时、幂等冲突与代理故障均遵循严格防重复扣费与零静默直连准则。"
          >
            <CodeSnippetBlock
              id="error-envelope"
              title="OpenAI 兼容错误信封样例"
              languageLabel="json"
              code={examples.errorEnvelopeJson}
              copiedId={copiedId}
              onCopy={(id, val, label) => void handleCopy(id, val, label)}
              testId="docs-error-envelope"
            />

            {/* 错误码速查表 */}
            <div className="console-scroll min-w-0 overflow-x-auto rounded-lg border border-[var(--border)]">
              <table className="w-full min-w-[620px] border-collapse text-left text-[12.5px]">
                <thead>
                  <tr className="border-b border-[var(--border)] bg-[var(--muted)]/55 text-[12px] text-[var(--muted-foreground)]">
                    <th className="w-[96px] px-3.5 py-2.5 font-medium">
                      HTTP 状态
                    </th>
                    <th className="w-[240px] px-3.5 py-2.5 font-medium">
                      标准化 error.code
                    </th>
                    <th className="px-3.5 py-2.5 font-medium">触发原因与处置建议</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--border)]/75 bg-[var(--card)]">
                  {ERROR_CODE_ROWS.map((row) => (
                    <tr key={row.status}>
                      <td className="px-3.5 py-2.5 align-top">
                        <Badge variant={row.tone}>{row.status}</Badge>
                      </td>
                      <td className="px-3.5 py-2.5 align-top">
                        <div className="flex flex-wrap gap-1">
                          {row.codes.map((code) => (
                            <code
                              key={code}
                              className="rounded bg-[var(--canvas)] px-1.5 py-0.5 font-mono-tech text-[11.5px] text-[var(--foreground)]"
                            >
                              {code}
                            </code>
                          ))}
                        </div>
                      </td>
                      <td className="px-3.5 py-2.5 align-top leading-relaxed text-[var(--muted-foreground)]">
                        {row.summary}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            {/* 幂等防重与强制代理准则 */}
            <div className="grid min-w-0 gap-3.5 md:grid-cols-2">
              <div className="min-w-0 rounded-lg border border-[var(--border)] bg-[var(--canvas)] p-4">
                <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                  幂等键与 verification_pending（502 / 504 / 409）准则
                </h3>
                <ul className="mt-2 list-disc space-y-1.5 pl-4 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                  <li>
                    <code className="font-mono-tech text-[var(--foreground)]">
                      Idempotency-Key
                    </code>{' '}
                    按调用方 API Key 隔离：相同指纹重放已成功结果且零出站；修改参数或参考图复用同一键返回{' '}
                    <code className="font-mono-tech text-[var(--foreground)]">
                      409 idempotency_conflict
                    </code>
                    。
                  </li>
                  <li>
                    首次提交窗口断连或超时返回{' '}
                    <code className="font-mono-tech text-[var(--foreground)]">
                      502 / 504 verification_pending
                    </code>
                    （已受理后客户端取消可能返回{' '}
                    <code className="font-mono-tech text-[var(--foreground)]">
                      503 verification_pending
                    </code>
                    ），同幂等键再次重放返回{' '}
                    <code className="font-mono-tech text-[var(--foreground)]">
                      409 verification_pending
                    </code>
                    ：<strong className="text-[var(--foreground)]">客户端必须按 error.code === &quot;verification_pending&quot;（而非仅判断 409）严禁自动重试或更换幂等键重提</strong>，并由管理员在「单图检测 → 待人工核验」裁决确认失败或释放重试。
                  </li>
                </ul>
              </div>

              <div className="min-w-0 rounded-lg border border-[var(--border)] bg-[var(--canvas)] p-4">
                <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                  强制代理零静默直连（429 / 503 proxy_unavailable）
                </h3>
                <ul className="mt-2 list-disc space-y-1.5 pl-4 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                  <li>
                    账号代理为空时按「账号 → 账号组 → 全局默认代理」解析；配置{' '}
                    <code className="font-mono-tech text-[var(--foreground)]">
                      direct
                    </code>{' '}
                    显式直连。
                  </li>
                  <li>
                    一旦生效策略要求走代理：节点并发租约满载返回{' '}
                    <code className="font-mono-tech text-[var(--foreground)]">
                      429 proxy_unavailable
                    </code>
                    （遵循{' '}
                    <code className="font-mono-tech text-[var(--foreground)]">
                      Retry-After
                    </code>
                    ），代理出口不可解析或建连失败返回{' '}
                    <code className="font-mono-tech text-[var(--foreground)]">
                      503 proxy_unavailable
                    </code>
                    ；<strong className="text-[var(--foreground)]">两种场景均绝不静默回退直连</strong>暴露真实出口 IP。
                  </li>
                </ul>
              </div>
            </div>

            {/* 运维操作风险分级 R0-R3 */}
            <div className="space-y-2.5">
              <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                控制台运维操作风险分级（R0–R3）
              </h3>
              <div className="grid min-w-0 gap-2.5 sm:grid-cols-2">
                {OPS_RISK_ROWS.map((row) => (
                  <div
                    key={row.level}
                    className="min-w-0 rounded-lg border border-[var(--border)] bg-[var(--canvas)] px-3.5 py-3"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="text-[12.5px] font-semibold text-[var(--foreground)]">
                        {row.level}
                      </span>
                      <Badge variant={row.tone}>{row.policy}</Badge>
                    </div>
                    <p className="mt-1.5 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                      {row.description}
                    </p>
                  </div>
                ))}
              </div>
            </div>
          </DocsSectionCard>
        </div>

        {/* 宽屏右侧吸顶章节目录（xl 显示，top-[74px] 避开 58px 吸顶页头） */}
        <aside
          aria-label="接口文档侧边目录"
          className="sticky top-[74px] hidden min-w-0 space-y-4 xl:block"
        >
          <div className="rounded-xl border border-[var(--border)] bg-[var(--card)] p-3.5 shadow-[var(--elevation-sm)]">
            <p className="px-2 pb-2 text-[11.5px] font-semibold tracking-[0.02em] text-[var(--muted-foreground)]">
              本页目录
            </p>
            <nav aria-label="本页章节目录" className="space-y-0.5">
              {DOC_TOC_ITEMS.map((item) => {
                const isActive = activeSection === item.id
                return (
                  <a
                    key={item.id}
                    href={`#${item.id}`}
                    onClick={(event) => handleJumpSection(event, item.id)}
                    aria-current={isActive ? 'location' : undefined}
                    className={cn(
                      'flex items-center gap-2 rounded-lg border-l-2 px-2.5 py-1.5 text-[12.5px] transition-colors',
                      isActive
                        ? 'border-[var(--primary)] bg-[var(--primary-soft)]/70 font-medium text-[var(--primary-text)]'
                        : 'border-transparent text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
                    )}
                  >
                    <span className="font-mono-tech text-[11px] opacity-75">
                      {item.order}
                    </span>
                    <span className="truncate">{item.title}</span>
                  </a>
                )
              })}
            </nav>
            <div className="mt-3 border-t border-[var(--border)] pt-2.5 px-2 text-[11.5px] leading-relaxed text-[var(--subtle-foreground)]">
              仅记录 3 条 /v1 公开图片接口；无在线试调，无真实密钥回显。
            </div>
          </div>
        </aside>
      </div>
    </div>
  )
}

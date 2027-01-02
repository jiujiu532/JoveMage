import * as React from 'react'
import { useNavigate } from '@tanstack/react-router'
import {
  AlertTriangle,
  ArrowRight,
  BookOpen,
  Check,
  Copy,
  KeyRound,
} from 'lucide-react'
import { toast } from 'sonner'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  API_KEY_PLACEHOLDER,
  BASE_URL_PLACEHOLDER,
  resolveDocsBaseUrl,
  resolveDocsChatGptModel,
} from '@/features/docs/docsExamples'
import { isPageAvailable } from '@/lib/navRegistry'
import { useSettingsConfigDomain } from './settingsConfigDomainStore'
import { SettingsRow, SettingsSection } from './SettingsSectionPrimitives'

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

/**
 * C06 子页 5：接口接入（`/settings/api-docs` · 纯只读接入概览）：
 * - 严禁读取或回显任何真实密钥或管理员会话凭据；
 * - 复用 `/docs` 的 `resolveDocsBaseUrl` / `resolveDocsChatGptModel` 安全校验与占位策略（未确认公网 `base_url` 时默认 `<YOUR_BASE_URL>`，本机访问源仅单独作为参考展示，不把静态路由前缀拼接为 API 前缀）；
 * - 完整开发者示例与多场景指南归属独立一级页面 `/docs`（由 `isPageAvailable('docs')` 门控展示直达入口，绝不放死链或克隆完整文档）；
 * - 不编造任何假开关、不提供在线试调、不参与 `.dk-dirty-bar`。
 */
export function SettingsApiDocsPage() {
  const navigate = useNavigate()
  const { baseline } = useSettingsConfigDomain()
  const [copiedId, setCopiedId] = React.useState<string | null>(null)
  const copyTimerRef = React.useRef<number | null>(null)
  const docsAvailable = isPageAvailable('docs')

  React.useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
      }
    }
  }, [])

  const resolvedBase = React.useMemo(
    () => resolveDocsBaseUrl(baseline?.baseUrl),
    [baseline?.baseUrl],
  )
  const resolvedModel = React.useMemo(
    () => resolveDocsChatGptModel(baseline, null),
    [baseline],
  )

  const effectiveOrigin = resolvedBase.effectiveBaseUrl
  const openAiBaseUrl = resolvedBase.openAiBaseUrl
  const chatGptModel = resolvedModel.model

  const safetyWarnings = React.useMemo(() => {
    const out: string[] = []
    if (resolvedBase.warning) out.push(resolvedBase.warning)
    if (resolvedModel.warning) out.push(resolvedModel.warning)
    return out
  }, [resolvedBase.warning, resolvedModel.warning])

  const endpointSummaries = React.useMemo(
    () => [
      {
        id: 'models',
        method: 'GET' as const,
        path: '/v1/models',
        title: '获取图片模型列表',
        summary: `按当前应用 API Key 授权范围返回已启用渠道的图片模型列表（ChatGPT 当前对外模型为 ${chatGptModel}；Vivify 与 igly 启用后分别提供 8 款各自模型）。`,
      },
      {
        id: 'generations',
        method: 'POST' as const,
        path: '/v1/images/generations',
        title: '文生图（图片生成）',
        summary: `OpenAI 兼容文生图接口，支持 model、prompt、n、size、quality、response_format（默认 b64_json，亦支持 url）。ChatGPT（${chatGptModel}）自动分流 Web / Codex；Vivify 与 igly 同样支持文生图。`,
      },
      {
        id: 'edits',
        method: 'POST' as const,
        path: '/v1/images/edits',
        title: '参考图编辑（图生图）',
        summary: `支持 multipart/form-data 上传多张参考图（image / image[]）与可选 PNG Alpha 蒙版（mask），亦支持 application/json（Base64 / Data URL），默认 response_format 为 b64_json。仅 ChatGPT 渠道支持编辑；Vivify 与 igly 仅支持文生图，调用编辑将直接返回 400 且零出站请求。`,
      },
    ],
    [chatGptModel],
  )

  const handleCopy = async (id: string, text: string, label: string) => {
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
  }

  return (
    <div className="w-full max-w-[840px] space-y-5 pb-12">
      {safetyWarnings.length > 0 && (
        <div
          role="alert"
          className="flex items-start gap-2.5 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-4 py-3 text-[12.5px] text-[var(--foreground)]"
        >
          <AlertTriangle
            className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
            aria-hidden="true"
          />
          <ul className="list-disc space-y-0.5 pl-4 text-[12px] leading-relaxed">
            {safetyWarnings.map((item) => (
              <li key={item}>{item}</li>
            ))}
          </ul>
        </div>
      )}

      <SettingsSection
        title="接入地址与鉴权说明"
        description="本页为纯只读接入摘要，绝不读取或展示任何真实 API 密钥明文与管理员会话凭据。"
        badge={<Badge variant="neutral">只读参考</Badge>}
        action={
          <div className="flex flex-wrap items-center gap-2">
            {docsAvailable && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => void navigate({ to: '/docs' })}
              >
                <BookOpen className="size-3.5" aria-hidden="true" />
                <span>完整接口文档</span>
                <ArrowRight className="size-3.5" aria-hidden="true" />
              </Button>
            )}
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => void navigate({ to: '/keys', search: {} })}
            >
              <KeyRound className="size-3.5" aria-hidden="true" />
              <span>前往 API 密钥</span>
              <ArrowRight className="size-3.5" aria-hidden="true" />
            </Button>
          </div>
        }
      >
        <SettingsRow
          label="对外服务根地址"
          description={
            resolvedBase.source === 'configured'
              ? '当前使用「基础配置 → 图片访问地址（base_url）」配置的对外地址。'
              : `未在基础配置确认公网 base_url 时默认占位 ${BASE_URL_PLACEHOLDER}（业务 /v1/* 固定位于服务根路径，不附带管理台静态路由前缀）。${resolvedBase.browserOriginReference ? `本机参考访问源：${resolvedBase.browserOriginReference}` : ''}`
          }
        >
          <div className="flex items-center justify-between gap-2 rounded-lg border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
            <code className="min-w-0 truncate font-mono-tech text-[12.5px] text-[var(--foreground)]">
              {effectiveOrigin}
            </code>
            <Button
              type="button"
              variant="ghost"
              size="xs"
              aria-label="复制对外服务根地址"
              onClick={() =>
                void handleCopy('origin', effectiveOrigin, '对外服务根地址')
              }
            >
              {copiedId === 'origin' ? (
                <Check className="size-3.5 text-[var(--status-normal)]" aria-hidden="true" />
              ) : (
                <Copy className="size-3.5" aria-hidden="true" />
              )}
              <span>{copiedId === 'origin' ? '已复制' : '复制'}</span>
            </Button>
          </div>
        </SettingsRow>

        <SettingsRow
          label="OpenAI SDK Base URL"
          description="填入兼容 OpenAI 图片接口的客户端或 SDK 作为 base_url（与管理台静态路由前缀独立）。"
        >
          <div className="flex items-center justify-between gap-2 rounded-lg border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
            <code className="min-w-0 truncate font-mono-tech text-[12.5px] text-[var(--foreground)]">
              {openAiBaseUrl}
            </code>
            <Button
              type="button"
              variant="ghost"
              size="xs"
              aria-label="复制 OpenAI Base URL"
              onClick={() =>
                void handleCopy('base-url', openAiBaseUrl, 'OpenAI Base URL')
              }
            >
              {copiedId === 'base-url' ? (
                <Check className="size-3.5 text-[var(--status-normal)]" aria-hidden="true" />
              ) : (
                <Copy className="size-3.5" aria-hidden="true" />
              )}
              <span>{copiedId === 'base-url' ? '已复制' : '复制'}</span>
            </Button>
          </div>
        </SettingsRow>

        <SettingsRow
          label="鉴权请求头模板"
          description="对外 /v1/* 接口仅接受独立应用 API Key（Bearer 鉴权），管理员 Cookie 会话不可调用业务接口。"
        >
          <div className="flex items-center justify-between gap-2 rounded-lg border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
            <code className="min-w-0 truncate font-mono-tech text-[12.5px] text-[var(--foreground)]">
              Authorization: Bearer {API_KEY_PLACEHOLDER}
            </code>
            <Button
              type="button"
              variant="ghost"
              size="xs"
              aria-label="复制鉴权请求头模板"
              onClick={() =>
                void handleCopy(
                  'auth-header',
                  `Authorization: Bearer ${API_KEY_PLACEHOLDER}`,
                  '鉴权请求头模板',
                )
              }
            >
              {copiedId === 'auth-header' ? (
                <Check className="size-3.5 text-[var(--status-normal)]" aria-hidden="true" />
              ) : (
                <Copy className="size-3.5" aria-hidden="true" />
              )}
              <span>{copiedId === 'auth-header' ? '已复制' : '复制'}</span>
            </Button>
          </div>
        </SettingsRow>

        <SettingsRow
          label="当前生效 ChatGPT 对外模型"
          description="动态同步「渠道设置 → ChatGPT」配置，修改保存后即实时生效。"
        >
          <div className="flex items-center justify-between gap-2 rounded-lg border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
            <code
              data-slot="api-docs-chatgpt-model"
              className="min-w-0 truncate font-mono-tech text-[12.5px] text-[var(--foreground)]"
            >
              {chatGptModel}
            </code>
            <Button
              type="button"
              variant="ghost"
              size="xs"
              aria-label="复制 ChatGPT 模型 ID"
              onClick={() =>
                void handleCopy('chatgpt-model', chatGptModel, 'ChatGPT 模型 ID')
              }
            >
              {copiedId === 'chatgpt-model' ? (
                <Check className="size-3.5 text-[var(--status-normal)]" aria-hidden="true" />
              ) : (
                <Copy className="size-3.5" aria-hidden="true" />
              )}
              <span>{copiedId === 'chatgpt-model' ? '已复制' : '复制'}</span>
            </Button>
          </div>
        </SettingsRow>

        <SettingsRow
          label="接口行为约束"
          description="调用前请确认响应格式与各渠道能力差异。"
          stacked
        >
          <ul className="list-disc space-y-1 pl-4 text-[12.5px] leading-relaxed text-[var(--muted-foreground)]">
            <li>
              默认 <code className="font-mono-tech text-[var(--foreground)]">response_format</code> 为{' '}
              <code className="font-mono-tech text-[var(--foreground)]">b64_json</code>
              （也可按需指定 <code className="font-mono-tech text-[var(--foreground)]">url</code>，返回的私有图片链接须由同一把 API Key 携带 Bearer 读取）。
            </li>
            <li>
              当前网关仅开放以下 3 条图片业务接口；ChatGPT 支持文生图与参考图编辑，Vivify 与 igly 仅支持文生图（对两者调用编辑接口将直接返回{' '}
              <code className="font-mono-tech text-[var(--foreground)]">400</code> 且零出站请求）。
            </li>
          </ul>
        </SettingsRow>
      </SettingsSection>

      <SettingsSection
        title="对外图片业务接口速览（共 3 条）"
        description="本页仅提供接口路径与能力边界速览，不内置在线试调，亦不携带任何真实密钥。"
      >
        {endpointSummaries.map((ep) => (
          <div key={ep.id} className="space-y-1.5 py-4">
            <div className="flex flex-wrap items-center gap-2">
              <Badge variant={ep.method === 'GET' ? 'info' : 'normal'}>
                {ep.method}
              </Badge>
              <code className="font-mono-tech text-[13px] font-semibold text-[var(--foreground)]">
                {ep.path}
              </code>
              <span className="text-[13px] font-medium text-[var(--foreground)]">
                · {ep.title}
              </span>
            </div>
            <p className="text-[12.5px] leading-relaxed text-[var(--muted-foreground)]">
              {ep.summary}
            </p>
          </div>
        ))}
      </SettingsSection>
    </div>
  )
}

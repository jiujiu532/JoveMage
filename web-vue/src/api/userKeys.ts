import apiClient from './client'
import { isValidGeneration } from '@/lib/ipPolicyValidation'

/**
 * 无角色独立多 API 密钥管理接口（R9 / AC9 / P5-04）。
 * 对接 Go 后端 `internal/httpapi/admin_keys.go`：
 *   - GET    /api/keys
 *   - POST   /api/keys
 *   - PATCH  /api/keys/{id}
 *   - POST   /api/keys/{id}/rotate
 *   - DELETE /api/keys/{id}
 */

export type ApiKeyAllowedRoute = 'web' | 'codex'

export interface ApiKeyUsageSummary {
  total_calls: number
  success_calls: number
  failed_calls: number
}

export interface ApiKeyControlMeta {
  /** 密钥域乐观并发版本号（非负整数，包含 0） */
  expected_generation?: number
  idempotency_key?: string
}

export interface ApiKeyItem {
  id: string
  name: string
  key_prefix: string
  enabled: boolean
  /**
   * 授权渠道白名单：
   *   - null：允许全部保留渠道
   *   - []：显式限制后无有效保留渠道（0 个可用渠道，受限）
   *   - string[]：允许指定的保留渠道（chatgpt / vivify / igly）
   */
  allowed_channels: string[] | null
  /**
   * ChatGPT 可选线路授权：
   *   - 未设置 / null / []：不限线路（Web + Codex 自动分流）
   *   - ['web']：仅 ChatGPT 网页（Web）
   *   - ['codex']：仅 Codex
   */
  allowed_routes?: ApiKeyAllowedRoute[] | null
  /** 单密钥 IP/CIDR 允许名单（空数组表示单密钥层不额外限制） */
  ip_allow?: string[]
  /** 单密钥 IP/CIDR 拒绝名单（黑名单优先） */
  ip_deny?: string[]
  created_at?: string | null
  rotated_at?: string | null
  last_used_at?: string | null
  usage_summary?: ApiKeyUsageSummary
}

export interface ApiKeysListResponse {
  items: ApiKeyItem[]
  generation?: number
}

export interface ApiKeySecretMutationResponse extends ApiKeysListResponse {
  item: ApiKeyItem
  /** 完整明文密钥：仅在首次创建或轮换成功响应中返回一次 */
  key: string
  current_generation?: number
  previous_generation?: number
}

export interface ApiKeyMutationResponse extends ApiKeysListResponse {
  item?: ApiKeyItem
  deleted?: string
  current_generation?: number
  previous_generation?: number
}

export interface ApiKeyCreatePayload extends ApiKeyControlMeta {
  name: string
  allowed_channels: string[] | null
  allowed_routes?: ApiKeyAllowedRoute[] | null
  ip_allow?: string[]
  ip_deny?: string[]
  enabled?: boolean
}

export interface ApiKeyUpdatePayload extends ApiKeyControlMeta {
  name?: string
  enabled?: boolean
  allowed_channels?: string[] | null
  allowed_routes?: ApiKeyAllowedRoute[] | null
  /** 省略保持原值；显式传 [] 清空 */
  ip_allow?: string[]
  /** 省略保持原值；显式传 [] 清空 */
  ip_deny?: string[]
}

function sanitizeControlMeta(meta?: ApiKeyControlMeta): ApiKeyControlMeta {
  const out: ApiKeyControlMeta = {}
  if (meta && isValidGeneration(meta.expected_generation)) {
    out.expected_generation = meta.expected_generation
  }
  const idem = typeof meta?.idempotency_key === 'string' ? meta.idempotency_key.trim() : ''
  if (idem) {
    out.idempotency_key = idem
  }
  return out
}

export const keysApi = {
  list: (options?: { signal?: AbortSignal }) =>
    apiClient.get<never, ApiKeysListResponse>('/api/keys', { signal: options?.signal }),

  create: (payload: ApiKeyCreatePayload) =>
    apiClient.post<ApiKeyCreatePayload, ApiKeySecretMutationResponse>('/api/keys', payload),

  update: (keyId: string, patch: ApiKeyUpdatePayload) =>
    apiClient.patch<ApiKeyUpdatePayload, ApiKeyMutationResponse>(
      `/api/keys/${encodeURIComponent(keyId)}`,
      patch,
    ),

  rotate: (keyId: string, meta?: ApiKeyControlMeta) =>
    apiClient.post<ApiKeyControlMeta, ApiKeySecretMutationResponse>(
      `/api/keys/${encodeURIComponent(keyId)}/rotate`,
      sanitizeControlMeta(meta),
    ),

  delete: (keyId: string, meta?: ApiKeyControlMeta) => {
    const body = sanitizeControlMeta(meta)
    return apiClient.delete<never, ApiKeyMutationResponse>(
      `/api/keys/${encodeURIComponent(keyId)}`,
      Object.keys(body).length > 0 ? { data: body } : undefined,
    )
  },
}

export type APIKeyItem = ApiKeyItem
export type CreateAPIKeyPayload = ApiKeyCreatePayload
export type UpdateAPIKeyPayload = ApiKeyUpdatePayload
export type UserKey = ApiKeyItem
export const userKeysApi = keysApi

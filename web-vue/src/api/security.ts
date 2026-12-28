import apiClient from './client'
import { isValidGeneration } from '@/lib/ipPolicyValidation'

/**
 * 全局业务级 IP/CIDR 黑白名单与可信反向代理独立管理接口（design.md §5）。
 *
 * 对接 Go 后端 `internal/httpapi/admin_ip_policy.go`：
 * - GET  /api/security/ip-policy
 * - POST /api/security/ip-policy
 *
 * 约定：
 * - 不与 `/api/settings` 混用，保存时一次提交完整 `ip_access: { allow, deny }`、
 *   `trusted_proxies` 以及 `expected_global_generation`、`expected_trusted_proxies_generation`（含 0）；
 * - 不混用平铺别名 `ip_allow` / `ip_deny`；
 * - 严格校验响应结构与非负整数版本号，绝不把缺失/损坏数据伪装成可保存的空策略或默认版本 0。
 */

export interface IpAccessRule {
  allow: string[]
  deny: string[]
}

export interface SecurityIpPolicy {
  ip_access: IpAccessRule
  trusted_proxies: string[]
  global_generation: number | null
  trusted_proxies_generation: number | null
}

export interface SecurityIpPolicySavePayload {
  ip_access: IpAccessRule
  trusted_proxies: string[]
  expected_global_generation: number
  expected_trusted_proxies_generation: number
}

export interface SecurityIpPolicySaveResponse extends SecurityIpPolicy {
  ok: boolean
}

function parseStrictStringArray(value: unknown, fieldName: string): string[] {
  if (!Array.isArray(value)) {
    throw new Error(`访问控制策略响应格式异常：${fieldName} 缺失或不是数组`)
  }
  const out: string[] = []
  for (const item of value) {
    if (typeof item !== 'string') {
      throw new Error(`访问控制策略响应格式异常：${fieldName} 包含非字符串项`)
    }
    out.push(item)
  }
  return out
}

function parseOptionalGeneration(value: unknown): number | null {
  return isValidGeneration(value) ? value : null
}

function normalizeSecurityIpPolicyResponse(raw: unknown): SecurityIpPolicy {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    throw new Error('访问控制策略响应格式异常，请稍后重试')
  }
  const record = raw as Record<string, unknown>
  const ipAccessRaw = record.ip_access
  if (!ipAccessRaw || typeof ipAccessRaw !== 'object' || Array.isArray(ipAccessRaw)) {
    throw new Error('访问控制策略响应缺少 ip_access 对象')
  }
  const ipAccessObj = ipAccessRaw as Record<string, unknown>

  return {
    ip_access: {
      allow: parseStrictStringArray(ipAccessObj.allow, 'ip_access.allow'),
      deny: parseStrictStringArray(ipAccessObj.deny, 'ip_access.deny'),
    },
    trusted_proxies: parseStrictStringArray(record.trusted_proxies, 'trusted_proxies'),
    global_generation: parseOptionalGeneration(record.global_generation),
    trusted_proxies_generation: parseOptionalGeneration(record.trusted_proxies_generation),
  }
}

export const securityApi = {
  async getIpPolicy(options?: { signal?: AbortSignal }): Promise<SecurityIpPolicy> {
    const response = await apiClient.get<never, unknown>('/api/security/ip-policy', {
      signal: options?.signal,
    })
    return normalizeSecurityIpPolicyResponse(response)
  },

  async saveIpPolicy(payload: SecurityIpPolicySavePayload): Promise<SecurityIpPolicySaveResponse> {
    if (!isValidGeneration(payload.expected_global_generation) || !isValidGeneration(payload.expected_trusted_proxies_generation)) {
      throw new Error('缺少合法的策略版本号，请先刷新访问控制策略')
    }
    // 严格按后端契约提交结构化 ip_access + trusted_proxies + 两个显式版本号（明确含 0），绝不混用平铺别名
    const body: SecurityIpPolicySavePayload = {
      ip_access: {
        allow: [...payload.ip_access.allow],
        deny: [...payload.ip_access.deny],
      },
      trusted_proxies: [...payload.trusted_proxies],
      expected_global_generation: payload.expected_global_generation,
      expected_trusted_proxies_generation: payload.expected_trusted_proxies_generation,
    }
    const response = await apiClient.post<SecurityIpPolicySavePayload, unknown>(
      '/api/security/ip-policy',
      body,
    )
    const parsed = normalizeSecurityIpPolicyResponse(response)
    const ok = Boolean((response as Record<string, unknown> | null)?.ok ?? true)
    return {
      ...parsed,
      ok,
    }
  },
}

import apiClient, { clearCsrfToken } from './client'
import type {
  AdminPasswordChangeRequest,
  AuthStatusResponse,
  LoginRequest,
  LoginResponse,
  SetupStatusResponse,
  SetupSubmitRequest,
  SetupSubmitResponse,
} from '@/types/api'

export const authApi = {
  async getSetupStatus() {
    return await apiClient.get<never, SetupStatusResponse>('/auth/setup', { timeout: 8000 })
  },

  async completeSetup(data: SetupSubmitRequest) {
    return await apiClient.post<SetupSubmitRequest, SetupSubmitResponse>('/auth/setup', data, {
      timeout: 25000,
    })
  },

  async login(data: LoginRequest) {
    // CSRF 写入由 authStore 按会话代次统一裁决，避免并发请求在微任务间隙相互覆写
    return await apiClient.post<LoginRequest, LoginResponse>('/auth/login', {
      password: data.password,
    })
  },

  async logout(csrfOverride?: string) {
    const token = String(csrfOverride || '').trim()
    const config = token
      ? { headers: { 'X-CSRF-Token': token } }
      : undefined
    // 不在 finally 中调用 clearCsrfToken()：由 authStore 按会话代次提前并受控清理，避免慢登出超时返回时抹除新会话 CSRF
    return await apiClient.post<Record<string, never>, { ok: boolean }>('/auth/logout', {}, config)
  },

  async checkAuth() {
    // 不在此直接修改全局 csrfToken：交由 authStore 校验 sessionEpoch 后统一同步，防止过期探测清空新会话 CSRF
    return await apiClient.get<never, AuthStatusResponse>('/auth/status', { timeout: 8000 })
  },

  async changePassword(data: AdminPasswordChangeRequest) {
    const response = await apiClient.post<AdminPasswordChangeRequest, { ok: boolean }>(
      '/api/auth/password',
      {
        current_password: data.current_password,
        new_password: data.new_password,
      },
    )
    // 密码重置成功后后端已撤销全部既有会话并清除 Cookie
    clearCsrfToken()
    return response
  },
}

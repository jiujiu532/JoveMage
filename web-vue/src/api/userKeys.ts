import apiClient from './client'

export interface UserKey {
  id: string
  name: string
  role: 'user' | 'admin'
  enabled: boolean
  /** 渠道白名单；null/缺省 = 全部渠道 */
  allowed_channels?: string[] | null
  created_at?: string | null
  last_used_at?: string | null
}

export interface UserKeysResponse {
  items: UserKey[]
}

export interface UserKeyCreateResponse extends UserKeysResponse {
  item: UserKey
  key: string
}

export interface UserKeyCreatePayload {
  name: string
  allowed_channels?: string[] | null
}

export interface UserKeyUpdatePayload {
  name?: string
  enabled?: boolean
  key?: string
  /** 显式 null/[] 表示重置为全部渠道 */
  allowed_channels?: string[] | null
}

export interface UserKeyUpdateResponse extends UserKeysResponse {
  item: UserKey
}

export const userKeysApi = {
  list: () => apiClient.get<never, UserKeysResponse>('/api/auth/users'),

  create: (payload: UserKeyCreatePayload) =>
    apiClient.post<UserKeyCreatePayload, UserKeyCreateResponse>('/api/auth/users', payload),

  update: (keyId: string, updates: UserKeyUpdatePayload) =>
    apiClient.post<UserKeyUpdatePayload, UserKeyUpdateResponse>(`/api/auth/users/${keyId}`, updates),

  delete: (keyId: string) =>
    apiClient.delete<never, UserKeysResponse>(`/api/auth/users/${keyId}`),
}

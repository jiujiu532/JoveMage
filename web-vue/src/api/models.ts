import apiClient from './client'

export interface OpenAIModel {
  id: string
  object?: string
  created?: number
  owned_by?: string
  root?: string
  parent?: string | null
}

export interface ModelListResponse {
  object?: string
  data: OpenAIModel[]
}

export interface ModelCatalogLine {
  channel_id: string
  line_id: string
  enabled: boolean
  wired: boolean
  configured_accounts: number
  available_accounts: number
  status: 'ready' | 'disabled' | 'unconfigured' | 'unavailable' | string
  supports_image: boolean
  supports_edit: boolean
  models: string[]
}

export interface ModelCatalogResponse {
  object?: 'model_catalog' | string
  image_models: string[]
  all_models?: string[]
  lines?: ModelCatalogLine[]
  source?: {
    image?: string
  }
  openai_models_endpoint?: string
}

export const modelsApi = {
  /** 管理端模型目录与三渠道四线路状态（受管理员会话 Cookie 鉴权） */
  catalog: () => apiClient.get<never, ModelCatalogResponse>('/api/model-catalog'),
}

import apiClient from './client'

export interface SolverHealthStats {
  success_rate?: number
  total?: number
  successes?: number
  failures?: number
}

export interface SolverHealthItem {
  url: string
  ok: boolean
  status?: number | string
  stats?: SolverHealthStats
}

export interface SolverHealthResponse {
  results?: SolverHealthItem[]
}

export interface SolverTestResult {
  ok: boolean
  elapsed_ms?: number
  token_len?: number
  error?: string | null
}

type TestSolveResponse = SolverTestResult & { result?: SolverTestResult }

export const solverApi = {
  /** 探活：对每个已配置 solver 发起连通探测，返回存活状态与成功率统计 */
  async health(): Promise<SolverHealthResponse> {
    return apiClient.get<never, SolverHealthResponse>('/api/solver/health')
  },

  /** 试解一次：真实求解 Cloudflare Turnstile demo，消耗一次求解额度 */
  async testSolve(): Promise<SolverTestResult> {
    const response = await apiClient.post<Record<string, never>, TestSolveResponse>('/api/solver/test-solve', {})
    if (response && typeof response === 'object' && response.result && typeof response.result === 'object') {
      return response.result
    }
    return response
  },
}

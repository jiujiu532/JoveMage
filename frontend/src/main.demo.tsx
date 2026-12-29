import './styles/globals.css'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { bootstrapDemoConsoleServices } from './demo/bootstrap'
import { initTheme } from './lib/theme'
import { App } from './App'
import { createConsoleQueryClient } from './router'

// 显式 F0 演示入口守卫：仅允许在 --mode demo 下挂载本地模拟数据源
if (!__DEMO_MODE__) {
  throw new Error(
    '[JoveMage Demo Guard] 演示入口仅限显式 demo 模式（--mode demo）。',
  )
}

initTheme()

const queryClient = createConsoleQueryClient()
const services = bootstrapDemoConsoleServices(queryClient)

const rootEl = document.getElementById('root')
if (!rootEl) {
  throw new Error('未找到 #root 挂载节点。')
}

createRoot(rootEl).render(
  <StrictMode>
    <App services={services} queryClient={queryClient} />
  </StrictMode>,
)

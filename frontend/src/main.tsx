import './styles/globals.css'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { bootstrapDemoConsoleServices } from './demo/bootstrap'
import { initTheme } from './lib/theme'
import { App } from './App'
import { createConsoleQueryClient } from './router'

// F0 显式模式守卫：确保仅在明确 demo 模式下挂载本地模拟数据源
if (!__DEMO_MODE__) {
  throw new Error(
    '[JoveMage F0 Guard] 当前入口仅限 F0 模拟预览模式（--mode demo）。',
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

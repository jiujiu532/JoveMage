import './styles/globals.css'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { bootstrapRealConsoleServices } from './api/bootstrap'
import { initTheme } from './lib/theme'
import { App } from './App'
import { createConsoleQueryClient } from './router'

// 正式候选入口严禁在演示模式下挂载，构建期与运行期双重隔离
if (__DEMO_MODE__) {
  throw new Error(
    '[JoveMage Build Guard] 真实控制台入口不允许在 demo 模式下执行，请改用 main.demo.tsx。',
  )
}

initTheme()

const queryClient = createConsoleQueryClient()
const services = bootstrapRealConsoleServices(queryClient)

const rootEl = document.getElementById('root')
if (!rootEl) {
  throw new Error('未找到 #root 挂载节点。')
}

createRoot(rootEl).render(
  <StrictMode>
    <App services={services} queryClient={queryClient} />
  </StrictMode>,
)

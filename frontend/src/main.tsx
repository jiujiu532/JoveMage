import './styles/globals.css'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { bootstrapRealConsoleServices } from './api/bootstrap'
import { initFontPreset } from './lib/font'
import { initTheme } from './lib/theme'
import { App } from './App'
import { createConsoleQueryClient } from './router'

initTheme()
initFontPreset()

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

import { createApp } from 'vue'
import { createPinia } from 'pinia'
import { nanocatZhCN, setNanocatLocale } from 'nanocat-ui'
import router from './router'
import { setUnauthorizedHandler } from './api/client'
import { runWithForcedNavigationBypass } from './composables/useUnsavedGuard'
import { resolveSafeLoginRedirect } from './router/target'
import { useAuthStore } from './stores/auth'
import { applyThemeMode, getStoredThemeMode } from './lib/theme'
import App from './App.vue'
import './style.css'
import './styles/features.css'

setNanocatLocale(nanocatZhCN)
applyThemeMode(getStoredThemeMode())

const app = createApp(App)
const pinia = createPinia()

app.use(pinia)

setUnauthorizedHandler(async () => {
  const authStore = useAuthStore()
  // 主动登出在途期间由登出流程负责干净跳转 { name: 'login' }，绝不抢跳带 redirect 的登录页
  if (authStore.isLoggingOut) {
    return
  }
  const current = router.currentRoute.value
  const currentName = String(current.name || '')

  if (currentName === 'login' || currentName === 'setup') {
    authStore.clearIdentity()
    return
  }

  const rawFullPath = String(current.fullPath || '')
  const hashIdx = rawFullPath.indexOf('#')
  const candidate = hashIdx >= 0 ? rawFullPath.slice(0, hashIdx) : rawFullPath
  // 改密在途引发的并发 401 与主动改密一致，强制跳干净登录页不附带 redirect
  const target = authStore.isPasswordChangeInFlight
    ? { name: 'login' as const }
    : (() => {
        const safe = resolveSafeLoginRedirect(candidate)
        return safe.valid && safe.fullPath !== '/'
          ? { name: 'login' as const, query: { redirect: safe.fullPath } }
          : { name: 'login' as const }
      })()

  await runWithForcedNavigationBypass(async () => {
    authStore.clearIdentity()
    await router.replace(target).catch(() => {})
  })
})

app.use(router)

app.mount('#app')

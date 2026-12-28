import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { authApi } from '@/api/auth'
import {
  bumpSessionEpoch,
  clearCsrfToken,
  getCsrfToken,
  getSessionEpoch,
  setCsrfToken,
} from '@/api/client'
import type {
  AuthStatusResponse,
  SetupDatabaseView,
  SetupSubmitRequest,
} from '@/types/api'

export const useAuthStore = defineStore('auth', () => {
  const isLoggedIn = ref(false)
  const isLoading = ref(false)
  const isLoggingIn = ref(false)
  const isLoggingOut = ref(false)
  const csrfToken = ref('')
  const version = ref('')
  const lastCheckedAt = ref(0)
  const hasCheckedOnce = ref(false)
  const needsSetup = ref(false)
  const setupInterrupted = ref(false)
  const setupChecked = ref(false)
  const setupDatabase = ref<SetupDatabaseView | null>(null)
  const isPasswordChangeInFlight = ref(false)
  const AUTH_CACHE_MS = 60000
  let checkPromise: Promise<boolean> | null = null
  let checkSeq = 0
  let logoutSeq = 0
  let setupCheckPromise: Promise<boolean> | null = null
  let setupCheckSeq = 0

  /** 单管理员架构下登录即唯一管理员 */
  const isAdmin = computed(() => isLoggedIn.value)

  function syncClientCsrfFromStore() {
    if (isLoggedIn.value && csrfToken.value) {
      setCsrfToken(csrfToken.value)
    } else {
      clearCsrfToken()
    }
  }

  function applyStatus(status: AuthStatusResponse | undefined | null) {
    const authed = Boolean(status?.authenticated)
    isLoggedIn.value = authed
    if (authed) {
      const nextCsrf = String(status?.csrf_token || '').trim()
      csrfToken.value = nextCsrf
      setCsrfToken(nextCsrf)
      version.value = String(status?.version || '').trim()
    } else {
      csrfToken.value = ''
      version.value = ''
      clearCsrfToken()
    }
  }

  function resetLocalIdentityState() {
    isLoggedIn.value = false
    csrfToken.value = ''
    version.value = ''
    lastCheckedAt.value = 0
    hasCheckedOnce.value = false
    checkPromise = null
    clearCsrfToken()
  }

  function clearIdentity() {
    bumpSessionEpoch()
    resetLocalIdentityState()
  }

  async function login(password: string) {
    isLoading.value = true
    isLoggingIn.value = true
    isLoggingOut.value = false
    // 登录开始即推进会话代次，使此前旧会话迟到的 401 或过期 checkAuth 探测自动失效
    const loginEpoch = bumpSessionEpoch()
    clearCsrfToken()
    checkPromise = null
    try {
      const loginResp = await authApi.login({ password })
      if (loginEpoch !== getSessionEpoch()) {
        syncClientCsrfFromStore()
        return false
      }
      // 登录提交返回后再次推进代次，确保登录在途期间发起的并发 checkAuth 过期响应无法覆写新会话
      const postLoginEpoch = bumpSessionEpoch()
      checkPromise = null
      applyStatus(loginResp)
      if (isLoggedIn.value && (!csrfToken.value || !version.value)) {
        const status = await authApi.checkAuth()
        if (postLoginEpoch !== getSessionEpoch()) {
          syncClientCsrfFromStore()
          return false
        }
        applyStatus(status)
      }
      if (isLoggedIn.value) {
        hasCheckedOnce.value = true
        lastCheckedAt.value = Date.now()
      }
      return isLoggedIn.value
    } catch (error) {
      if (loginEpoch === getSessionEpoch()) {
        clearIdentity()
      } else {
        syncClientCsrfFromStore()
      }
      throw error
    } finally {
      isLoggingIn.value = false
      isLoading.value = false
    }
  }

  async function logout() {
    if (isLoggingOut.value) return
    const logoutCsrf = csrfToken.value || getCsrfToken()
    const wasLoggedIn = isLoggedIn.value
    const myLogoutSeq = ++logoutSeq
    isLoggingOut.value = true
    // 立即推进代次并清空本地身份与全局 CSRF：
    // 1. 此前在途请求的迟到 401 因代次过期自动丢弃；
    // 2. 登出在途期间任何并发轮询不携带旧 CSRF 且由 isLoggingOut 阻止抢跳带 redirect 登录页；
    // 3. 通过显式 logoutCsrf 保证本次 /auth/logout 仍能通过后端 CSRF 校验。
    const logoutEpoch = bumpSessionEpoch()
    resetLocalIdentityState()
    try {
      if (wasLoggedIn) {
        await authApi.logout(logoutCsrf)
      }
    } catch {
      // 会话已过期或网络断开时仍保持本地退出状态
    } finally {
      if (logoutSeq === myLogoutSeq) {
        isLoggingOut.value = false
      }
      // 仅当会话代次未前进（未在慢登出期间建立新会话）时再次确保清理，绝不抹除新会话与新 CSRF
      if (logoutEpoch === getSessionEpoch()) {
        resetLocalIdentityState()
      }
    }
  }

  async function changePassword(currentPassword: string, newPassword: string) {
    // 标记改密在途：若后端吊销会话瞬间并发轮询先返回 401，强制跳转无 redirect 登录页（design.md §2.4），
    // 同时不影响 /api/auth/password 本身返回 invalid_credentials 时停留在弹窗重试。
    isPasswordChangeInFlight.value = true
    try {
      await authApi.changePassword({
        current_password: currentPassword,
        new_password: newPassword,
      })
      clearIdentity()
    } finally {
      isPasswordChangeInFlight.value = false
    }
  }

  async function checkAuth(force = false) {
    const now = Date.now()
    if (!force && hasCheckedOnce.value && now - lastCheckedAt.value < AUTH_CACHE_MS) {
      return isLoggedIn.value
    }
    if (!force && checkPromise) {
      return checkPromise
    }

    const probeEpoch = getSessionEpoch()
    const myCheckSeq = ++checkSeq
    const pending = (async () => {
      try {
        const status = await authApi.checkAuth()
        // 探测在途期间若正在登录或发生登出、改密、401 失效导致代次变化，严禁恢复旧身份或污染 CSRF
        if (isLoggingIn.value || probeEpoch !== getSessionEpoch()) {
          syncClientCsrfFromStore()
          return isLoggedIn.value
        }
        applyStatus(status)
        hasCheckedOnce.value = true
        lastCheckedAt.value = Date.now()
        return isLoggedIn.value
      } catch {
        // 登录在途并发 checkAuth 失败绝不调用 clearIdentity() 推进 sessionEpoch，防止破坏正在成功的登录
        if (!isLoggingIn.value && probeEpoch === getSessionEpoch()) {
          clearIdentity()
        } else {
          syncClientCsrfFromStore()
        }
        return isLoggedIn.value
      } finally {
        if (checkSeq === myCheckSeq) {
          checkPromise = null
        }
      }
    })()

    checkPromise = pending
    return await pending
  }

  async function checkSetup(force = false) {
    // 已探测过则直接复用当前状态，避免路由守卫与安装页挂载重复请求 /auth/setup；
    // 显式 force=true 时重新向后端核实最新状态。
    if (!force && setupChecked.value) {
      return needsSetup.value
    }
    if (!force && setupCheckPromise) {
      return setupCheckPromise
    }

    const mySetupSeq = ++setupCheckSeq
    const pending = (async () => {
      try {
        const status = await authApi.getSetupStatus()
        needsSetup.value = Boolean(status?.needs_setup)
        setupInterrupted.value = Boolean(status?.interrupted)
        setupDatabase.value = needsSetup.value ? (status?.database ?? null) : null
        setupChecked.value = true
        return needsSetup.value
      } catch {
        // 探测异常时不误导跳转安装页，交由后续登录或错误提示处理。
        return needsSetup.value
      } finally {
        if (setupCheckSeq === mySetupSeq) {
          setupCheckPromise = null
        }
      }
    })()

    setupCheckPromise = pending
    return await pending
  }

  async function completeSetup(payload: SetupSubmitRequest) {
    isLoading.value = true
    try {
      await authApi.completeSetup(payload)
      needsSetup.value = false
      setupInterrupted.value = false
      setupChecked.value = true
      setupDatabase.value = null
      clearIdentity()
    } finally {
      isLoading.value = false
    }
  }

  return {
    isLoggedIn,
    isLoading,
    isLoggingIn,
    isLoggingOut,
    csrfToken,
    version,
    isAdmin,
    needsSetup,
    setupInterrupted,
    setupChecked,
    setupDatabase,
    isPasswordChangeInFlight,
    login,
    logout,
    changePassword,
    checkAuth,
    checkSetup,
    completeSetup,
    clearIdentity,
  }
})

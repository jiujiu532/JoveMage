import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { authApi } from '@/api/auth'
import { getAuthToken } from '@/api/client'
import type { AuthStatusResponse } from '@/types/api'

type AuthRole = 'admin' | 'user' | ''

function normalizeRole(value: unknown): AuthRole {
  const role = String(value || '').trim().toLowerCase()
  return role === 'admin' || role === 'user' ? role : ''
}

export const useAuthStore = defineStore('auth', () => {
  const isLoggedIn = ref(false)
  const isLoading = ref(false)
  const role = ref<AuthRole>('')
  const subjectId = ref('')
  const name = ref('')
  /** 密钥渠道白名单；null = 全部渠道（admin 亦为 null） */
  const allowedChannels = ref<string[] | null>(null)
  const lastCheckedAt = ref(0)
  const AUTH_CACHE_MS = 60000
  let checkPromise: Promise<boolean> | null = null

  const isAdmin = computed(() => role.value === 'admin')
  const isUser = computed(() => role.value === 'user')

  /** 渠道是否在当前密钥白名单内；null（不限）/admin → 恒 true */
  function isChannelAllowed(channelId: string): boolean {
    if (isAdmin.value) return true
    const allowed = allowedChannels.value
    if (!allowed || !allowed.length) return true
    return allowed.includes(channelId)
  }

  function normalizeAllowedChannels(value: unknown): string[] | null {
    if (!Array.isArray(value)) return null
    const list = value.map((item) => String(item || '').trim().toLowerCase()).filter(Boolean)
    return list.length ? list : null
  }

  function applyStatus(status: AuthStatusResponse | undefined | null) {
    isLoggedIn.value = Boolean(status?.authenticated)
    role.value = isLoggedIn.value ? normalizeRole(status?.role) : ''
    subjectId.value = isLoggedIn.value ? String(status?.subject_id || '') : ''
    name.value = isLoggedIn.value ? String(status?.name || '') : ''
    allowedChannels.value = isLoggedIn.value ? normalizeAllowedChannels(status?.allowed_channels) : null
  }

  function clearIdentity() {
    isLoggedIn.value = false
    role.value = ''
    subjectId.value = ''
    name.value = ''
    allowedChannels.value = null
  }

  // 登录
  async function login(password: string) {
    isLoading.value = true
    try {
      await authApi.login({ password })
      const status = await authApi.checkAuth()
      applyStatus(status)
      lastCheckedAt.value = Date.now()
      return isLoggedIn.value
    } catch (error) {
      clearIdentity()
      throw error
    } finally {
      isLoading.value = false
    }
  }

  // 登出
  async function logout() {
    try {
      await authApi.logout()
    } finally {
      clearIdentity()
      lastCheckedAt.value = 0
    }
  }

  // 检查登录状态
  async function checkAuth() {
    if (!getAuthToken()) {
      clearIdentity()
      lastCheckedAt.value = 0
      checkPromise = null
      return false
    }
    const now = Date.now()
    if (now - lastCheckedAt.value < AUTH_CACHE_MS) {
      return isLoggedIn.value
    }
    if (checkPromise) {
      return checkPromise
    }
    try {
      checkPromise = (async () => {
        const status = await authApi.checkAuth()
        applyStatus(status)
        lastCheckedAt.value = Date.now()
        return isLoggedIn.value
      })()
      return await checkPromise
    } catch (error) {
      clearIdentity()
      lastCheckedAt.value = 0
      return false
    } finally {
      checkPromise = null
    }
  }

  return {
    isLoggedIn,
    isLoading,
    role,
    subjectId,
    name,
    allowedChannels,
    isAdmin,
    isUser,
    isChannelAllowed,
    login,
    logout,
    checkAuth,
    clearIdentity,
  }
})

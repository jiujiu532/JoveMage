import { computed, ref } from 'vue'
import { useAuthStore } from '@/stores/auth'
import { useToast } from '@/composables/useToast'
import {
  FALLBACK_RELEASES,
  isNewerVersion,
  normalizeVersionTag,
  parseGithubReleases,
  type ReleaseInfo,
} from '@/lib/release'

const releasePageUrl = 'https://github.com/jiujiu532/JoveMage/releases'
const githubReleasesApiUrl = 'https://api.github.com/repos/jiujiu532/JoveMage/releases?per_page=10'
const updateCheckingMessage = '正在获取发布信息...'

/**
 * 系统版本与发布说明（R10 / AC10）：
 * - 未登录时不发起任何版本探测请求；
 * - 已登录管理员仅从 `GET /auth/status` / `POST /auth/login` 返回的 `version` 字段读取当前系统版本。
 */
export function useAppVersion() {
  const authStore = useAuthStore()
  const toast = useToast()
  const isUpdateDialogOpen = ref(false)
  const isCheckingUpdate = ref(false)
  const latestVersionTag = ref('')
  const releaseEntries = ref<ReleaseInfo[]>([...FALLBACK_RELEASES])
  const updateCheckMessage = ref('')

  const currentVersionLabel = computed(() => normalizeVersionTag(authStore.version || ''))
  const latestVersionLabel = computed(() =>
    normalizeVersionTag(latestVersionTag.value || currentVersionLabel.value || releaseEntries.value[0]?.version || ''),
  )
  const versionButtonText = computed(() => currentVersionLabel.value || '版本')

  async function loadCurrentVersion() {
    if (!authStore.isLoggedIn) return
    if (!authStore.version) {
      await authStore.checkAuth(true)
    }
  }

  async function checkForUpdates(showMessage = true) {
    if (isCheckingUpdate.value) return
    isCheckingUpdate.value = true
    updateCheckMessage.value = updateCheckingMessage
    try {
      const response = await fetch(githubReleasesApiUrl, {
        headers: { Accept: 'application/vnd.github+json' },
      })
      if (!response.ok) {
        throw new Error(`GitHub HTTP ${response.status}`)
      }
      const payload = await response.json()
      const remoteReleases = parseGithubReleases(payload)
      if (remoteReleases.length) {
        releaseEntries.value = remoteReleases
        latestVersionTag.value = normalizeVersionTag(remoteReleases[0].version)
      } else if (!releaseEntries.value.length) {
        releaseEntries.value = [...FALLBACK_RELEASES]
      }

      if (currentVersionLabel.value && latestVersionTag.value) {
        const hasNewer = isNewerVersion(latestVersionLabel.value, currentVersionLabel.value)
        const message = hasNewer
          ? `发现新版本：${latestVersionLabel.value}`
          : `当前已是最新版本：${currentVersionLabel.value}`
        updateCheckMessage.value = message
        if (showMessage) {
          if (hasNewer) toast.info(message)
          else toast.success(message)
        }
      } else {
        updateCheckMessage.value = '已同步发布记录。'
        if (showMessage) toast.info(updateCheckMessage.value)
      }
    } catch {
      if (!releaseEntries.value.length) {
        releaseEntries.value = [...FALLBACK_RELEASES]
      }
      updateCheckMessage.value = '无法连接 GitHub Releases，当前展示内置版本说明。'
      if (showMessage) toast.warning(updateCheckMessage.value)
    } finally {
      isCheckingUpdate.value = false
    }
  }

  function openUpdateDialog() {
    isUpdateDialogOpen.value = true
    if (!releaseEntries.value.length) {
      releaseEntries.value = [...FALLBACK_RELEASES]
    }
    updateCheckMessage.value = currentVersionLabel.value
      ? `当前运行版本：${currentVersionLabel.value}`
      : ''
  }

  function openReleasePage() {
    window.open(releasePageUrl, '_blank', 'noopener,noreferrer')
  }

  return {
    isUpdateDialogOpen,
    isCheckingUpdate,
    latestVersionTag,
    releaseEntries,
    updateCheckMessage,
    currentVersionLabel,
    latestVersionLabel,
    versionButtonText,
    loadCurrentVersion,
    checkForUpdates,
    openUpdateDialog,
    openReleasePage,
  }
}

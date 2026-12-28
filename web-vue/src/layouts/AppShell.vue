<template>
  <div class="shell-root flex h-[100dvh] min-h-0 flex-col">
    <div class="flex min-h-0 flex-1 flex-col lg:flex-row">
      <div
        v-if="isSidebarOpen"
        class="fixed inset-0 z-30 bg-black/20 lg:hidden"
        @click="isSidebarOpen = false"
      ></div>
      <aside
        class="shell-sidebar fixed inset-y-0 left-0 z-40 flex w-64 -translate-x-full flex-col overflow-x-hidden border-r border-border bg-card
               transition-[transform,width] duration-200 ease-out will-change-[transform,width] transform-gpu lg:static lg:h-full lg:w-[var(--sidebar-width)] lg:translate-x-0 lg:bg-card
               lg:sticky lg:top-0 lg:border-b-0 lg:border-r"
        :class="[isSidebarOpen ? 'translate-x-0' : '']"
        :style="sidebarStyle"
        :role="isSidebarOpen ? 'dialog' : undefined"
        :aria-modal="isSidebarOpen ? 'true' : undefined"
        :aria-label="isSidebarOpen ? '导航菜单' : undefined"
      >
        <!-- 侧栏顶：三原色功能条 -->
        <div class="grid h-1.5 shrink-0 grid-cols-3" aria-hidden="true">
          <span class="bg-[var(--bauhaus-blue)]" />
          <span class="bg-[var(--bauhaus-red)]" />
          <span class="bg-[var(--bauhaus-yellow)]" />
        </div>
        <div
          class="flex h-16 items-center pt-3 lg:h-[4.5rem] lg:pt-4"
          :class="isSidebarRail ? 'justify-center px-2' : 'justify-between px-6'"
        >
          <div class="flex items-center gap-2.5" :class="isSidebarRail ? 'gap-0 justify-center w-full' : ''">
            <BauhausBrandMark
              :size="isSidebarRail ? 28 : 32"
              root-class="shrink-0 text-foreground"
            />
            <div v-if="!isSidebarRail" class="min-w-0">
              <p class="ui-section-title tracking-tight">JoveMage</p>
              <p class="mt-0.5 text-[10px] font-medium uppercase tracking-[0.22em] text-muted-foreground">
                Console
              </p>
            </div>
          </div>
        </div>

        <nav
          class="flex-1 pb-3 pt-3 lg:pt-4"
          :class="isSidebarRail ? 'px-2' : 'px-3'"
        >
          <p
            v-if="!isSidebarRail"
            class="bh-kicker px-3 pb-2"
          >
            导航
          </p>
          <div class="space-y-1">
            <RouterLink
              v-for="item in PRIMARY_NAV_PAGES"
              :key="item.name"
              :to="navLinkTarget(item)"
              class="group flex items-center overflow-hidden rounded-sm border border-transparent py-1.5 text-sm font-medium transition-colors"
              :class="navItemClass(item.parentNav!)"
              :title="isSidebarRail ? item.title : undefined"
              @mouseenter="prefetchNavView(item.parentNav!)"
              @focus="prefetchNavView(item.parentNav!)"
              @click="handleNavClick"
            >
              <span
                class="nav-icon inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-sm border transition-all duration-200 ease-out"
                :class="navIconClass(item.parentNav!)"
              >
                <svg aria-hidden="true" viewBox="0 0 24 24" class="h-[18px] w-[18px]" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
                  <path :d="item.icon" />
                </svg>
              </span>
              <span
                v-if="!isSidebarRail"
                class="nav-label flex-1 min-w-0 truncate font-[family-name:var(--font-display)] tracking-wide transition-all duration-200"
              >{{ item.title }}</span>
            </RouterLink>
          </div>
          <div v-if="UTILITY_NAV_PAGES.length" class="mt-4 border-t-2 border-border pt-3">
            <p
              v-if="!isSidebarRail"
              class="bh-kicker px-3 pb-2"
            >
              诊断与文档
            </p>
            <div class="space-y-1">
              <RouterLink
                v-for="item in UTILITY_NAV_PAGES"
                :key="item.name"
                :to="navLinkTarget(item)"
                class="group flex items-center overflow-hidden rounded-sm border border-transparent py-1.5 text-sm font-medium transition-colors"
                :class="navItemClass(item.parentNav!)"
                :title="isSidebarRail ? item.title : undefined"
                @mouseenter="prefetchNavView(item.parentNav!)"
                @focus="prefetchNavView(item.parentNav!)"
                @click="handleNavClick"
              >
                <span
                  class="nav-icon inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-sm border transition-all duration-200 ease-out"
                  :class="navIconClass(item.parentNav!)"
                >
                  <svg aria-hidden="true" viewBox="0 0 24 24" class="h-[18px] w-[18px]" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
                    <path :d="item.icon" />
                  </svg>
                </span>
                <span
                  v-if="!isSidebarRail"
                  class="nav-label flex-1 min-w-0 truncate font-[family-name:var(--font-display)] tracking-wide transition-all duration-200"
                >{{ item.title }}</span>
              </RouterLink>
            </div>
          </div>
        </nav>

        <div class="mt-auto border-t border-border py-3" :class="isSidebarRail ? 'px-2' : 'px-6'">
          <div
            class="flex items-center gap-3"
            :class="isSidebarRail ? 'justify-center' : ''"
          >
            <Button
              v-if="!isSidebarRail"
              size="sm"
              variant="outline"
              block
              :disabled="authStore.isLoggingOut"
              root-class="justify-center rounded-sm text-muted-foreground"
              @click="handleLogout"
            >
              {{ authStore.isLoggingOut ? '退出中...' : '退出登录' }}
            </Button>
            <Button
              size="xs"
              variant="outline"
              icon-only
              root-class="hidden shrink-0 rounded-sm text-muted-foreground lg:inline-flex"
              @click="isSidebarCollapsed = !isSidebarCollapsed"
              :title="isSidebarCollapsed ? '展开侧边栏' : '收起侧边栏'"
            >
              <svg
                aria-hidden="true"
                viewBox="0 0 24 24"
                class="h-4 w-4 shrink-0"
                fill="currentColor"
              >
                <path d="M6 4h2v16H6V4zm4 4h8v2h-8V8zm0 6h8v2h-8v-2z" />
              </svg>
            </Button>
          </div>
        </div>
      </aside>

      <main class="relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden lg:ml-0">
        <div
          v-if="isRoutePending"
          class="route-pending-bar"
          role="status"
          :aria-label="routePendingText"
        ></div>

        <header
          class="shell-header flex min-w-0 shrink-0 items-center justify-between gap-2 border-b border-border bg-card px-3 py-3 sm:gap-3 sm:px-4 sm:py-4 lg:gap-4 lg:px-10 lg:py-5"
        >
          <div class="flex min-w-0 items-center gap-2 sm:gap-3">
            <Button
              size="xs"
              variant="outline"
              icon-only
              root-class="shrink-0 lg:hidden"
              @click="isSidebarOpen = true"
              aria-label="打开导航"
            >
              <svg aria-hidden="true" viewBox="0 0 24 24" class="h-5 w-5" fill="currentColor">
                <path d="M4 6h16v2H4V6zm0 5h16v2H4v-2zm0 5h16v2H4v-2z" />
              </svg>
            </Button>
            <BauhausBrandMark :size="32" root-class="shrink-0 text-foreground lg:hidden" />
            <BauhausBrandMark :size="36" root-class="hidden shrink-0 text-foreground lg:block" />
            <div class="flex min-w-0 items-center gap-2">
              <h2 class="truncate text-lg font-semibold tracking-tight text-foreground sm:text-xl lg:text-2xl">
                {{ currentPageTitle }}
              </h2>
            </div>
          </div>
          <div class="flex shrink-0 items-center gap-1.5 sm:gap-2 lg:gap-3">
            <Button
              size="sm"
              variant="outline"
              icon-only
              root-class="shell-header-icon-btn"
              @click="cycleThemeMode"
              :title="themeButtonTitle"
              :aria-label="themeButtonTitle"
            >
              <!-- light: 太阳 -->
              <svg
                v-if="themeMode === 'light'"
                aria-hidden="true"
                viewBox="0 0 24 24"
                class="h-[18px] w-[18px]"
                fill="none"
                stroke="currentColor"
                stroke-width="1.8"
                stroke-linecap="round"
                stroke-linejoin="round"
              >
                <circle cx="12" cy="12" r="4" />
                <path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M4.93 19.07l1.41-1.41M17.66 6.34l1.41-1.41" />
              </svg>
              <!-- dark: 月亮 -->
              <svg
                v-else-if="themeMode === 'dark'"
                aria-hidden="true"
                viewBox="0 0 24 24"
                class="h-[18px] w-[18px]"
                fill="none"
                stroke="currentColor"
                stroke-width="1.8"
                stroke-linecap="round"
                stroke-linejoin="round"
              >
                <path d="M21 14.5A8.5 8.5 0 0 1 9.5 3 7 7 0 1 0 21 14.5z" />
              </svg>
              <!-- system: 显示器 -->
              <svg
                v-else
                aria-hidden="true"
                viewBox="0 0 24 24"
                class="h-[18px] w-[18px]"
                fill="none"
                stroke="currentColor"
                stroke-width="1.8"
                stroke-linecap="round"
                stroke-linejoin="round"
              >
                <rect x="3" y="4" width="18" height="12" rx="1.5" />
                <path d="M8 20h8M12 16v4" />
              </svg>
            </Button>
            <Button
              size="sm"
              variant="outline"
              icon-only
              root-class="shell-header-icon-btn"
              @click="refreshPage"
              title="刷新"
              aria-label="刷新"
            >
              <svg
                aria-hidden="true"
                viewBox="0 0 24 24"
                class="h-[18px] w-[18px]"
                fill="none"
                stroke="currentColor"
                stroke-width="1.8"
                stroke-linecap="round"
                stroke-linejoin="round"
              >
                <path d="M21 12a9 9 0 1 1-2.64-6.36" />
                <path d="M21 3v6h-6" />
              </svg>
            </Button>
            <Button
              size="sm"
              variant="outline"
              icon-only
              root-class="shell-header-icon-btn"
              @click="openPasswordModal"
              title="修改管理员密码"
              aria-label="修改管理员密码"
            >
              <svg
                aria-hidden="true"
                viewBox="0 0 24 24"
                class="h-[18px] w-[18px]"
                fill="none"
                stroke="currentColor"
                stroke-width="1.8"
                stroke-linecap="round"
                stroke-linejoin="round"
              >
                <rect x="4" y="11" width="16" height="10" rx="1.5" />
                <path d="M8 11V7a4 4 0 0 1 8 0v4" />
              </svg>
            </Button>
            <Button
              size="sm"
              variant="outline"
              icon-only
              root-class="shell-header-icon-btn"
              @click="openUpdateDialog"
              :title="`版本 ${versionButtonText}，查看版本说明`"
              :aria-label="`版本 ${versionButtonText}，查看版本说明`"
            >
              <svg
                aria-hidden="true"
                viewBox="0 0 24 24"
                class="h-[18px] w-[18px]"
                fill="currentColor"
              >
                <path d="M12 2C6.477 2 2 6.484 2 12.017c0 4.425 2.865 8.18 6.839 9.504.5.092.682-.217.682-.483 0-.237-.008-.868-.013-1.703-2.782.605-3.369-1.343-3.369-1.343-.454-1.158-1.11-1.466-1.11-1.466-.908-.62.069-.608.069-.608 1.003.07 1.531 1.032 1.531 1.032.892 1.53 2.341 1.088 2.91.832.092-.647.35-1.088.636-1.338-2.22-.253-4.555-1.113-4.555-4.951 0-1.093.39-1.988 1.029-2.688-.103-.253-.446-1.272.098-2.65 0 0 .84-.27 2.75 1.026A9.564 9.564 0 0 1 12 6.844c.85.004 1.705.115 2.504.337 1.909-1.296 2.747-1.027 2.747-1.027.546 1.379.202 2.398.1 2.651.64.7 1.028 1.595 1.028 2.688 0 3.848-2.339 4.695-4.566 4.943.359.309.678.92.678 1.855 0 1.338-.012 2.419-.012 2.747 0 .268.18.58.688.482A10.019 10.019 0 0 0 22 12.017C22 6.484 17.522 2 12 2z" />
              </svg>
            </Button>
            <Button
              size="sm"
              variant="outline"
              icon-only
              root-class="shell-header-icon-btn"
              @click="openApiInfo"
              title="接口接入速览"
              aria-label="接口接入速览"
            >
              <svg
                aria-hidden="true"
                viewBox="0 0 24 24"
                class="h-[18px] w-[18px]"
                fill="none"
                stroke="currentColor"
                stroke-width="1.8"
                stroke-linecap="round"
                stroke-linejoin="round"
              >
                <path d="M8 6 3 12l5 6" />
                <path d="m16 6 5 6-5 6" />
              </svg>
            </Button>
          </div>
        </header>

        <div class="shell-content relative min-h-0 flex-1 overflow-x-hidden overflow-y-auto bg-background px-3 pb-6 pt-4 lg:px-10 lg:pb-10 lg:pt-10">
          <RouterView v-slot="{ Component, route: currentRoute }">
            <Suspense :timeout="120">
              <template #default>
                <div class="route-view-content">
                  <KeepAlive :include="cachedRouteNames" :max="cachedRouteMax">
                    <component
                      :is="Component"
                      :key="resolveShellKey(currentRoute)"
                    />
                  </KeepAlive>
                </div>
              </template>
              <template #fallback>
                <PageLoadingState
                  :title="routePendingText"
                  description="正在准备页面内容..."
                  compact
                  dashed
                />
              </template>
            </Suspense>
          </RouterView>
        </div>
      </main>
    </div>

    <ApiInfoModal
      :open="isApiInfoOpen"
      :api-base-url="apiBaseUrl"
      :api-sdk-url="apiSdkUrl"
      :supported-image-models="supportedImageModels"
      @close="isApiInfoOpen = false"
    />

    <ReleaseNotesModal
      :open="isUpdateDialogOpen"
      :current-version-label="currentVersionLabel"
      :latest-version-label="latestVersionLabel"
      :is-checking-update="isCheckingUpdate"
      :update-check-message="updateCheckMessage"
      :release-entries="releaseEntries"
      @close="isUpdateDialogOpen = false"
      @check-updates="checkForUpdates(true)"
      @open-release-page="openReleasePage"
    />

    <ModalShell
      :open="isPasswordModalOpen"
      max-width="28rem"
      :z-index="110"
      panel-class="p-6"
      close-on-backdrop
      @close="closePasswordModal"
    >
      <ModalHeader
        title="修改管理员密码"
        subtitle="更新后当前及历史管理员会话将立即失效，需使用新密码重新登录。"
        title-class="ui-subsection-title"
        :bordered="false"
        flush
        @close="closePasswordModal"
      />
      <form class="mt-4 space-y-4" @submit.prevent="submitPasswordChange">
        <div class="space-y-1.5">
          <label class="ui-field-label" for="admin-current-password">当前管理员密码</label>
          <Input
            id="admin-current-password"
            v-model="passwordForm.currentPassword"
            type="password"
            autocomplete="current-password"
            placeholder="输入当前管理员密码"
            :disabled="isChangingPassword"
          />
        </div>
        <div class="space-y-1.5">
          <label class="ui-field-label" for="admin-new-password">新管理员密码</label>
          <Input
            id="admin-new-password"
            v-model="passwordForm.newPassword"
            type="password"
            autocomplete="new-password"
            placeholder="至少 8 位且不能与当前密码相同"
            :disabled="isChangingPassword"
          />
        </div>
        <div class="space-y-1.5">
          <label class="ui-field-label" for="admin-confirm-password">确认新密码</label>
          <Input
            id="admin-confirm-password"
            v-model="passwordForm.confirmPassword"
            type="password"
            autocomplete="new-password"
            placeholder="再次输入新管理员密码"
            :disabled="isChangingPassword"
          />
        </div>
        <ModalFooter class="mt-6" :bordered="false" flush>
          <Button
            type="button"
            size="sm"
            variant="outline"
            :disabled="isChangingPassword"
            @click="closePasswordModal"
          >
            取消
          </Button>
          <Button
            type="submit"
            size="sm"
            variant="primary"
            :disabled="isChangingPassword || !passwordForm.currentPassword || !passwordForm.newPassword || !passwordForm.confirmPassword"
          >
            {{ isChangingPassword ? '提交中...' : '确认修改并重登' }}
          </Button>
        </ModalFooter>
      </form>
    </ModalShell>

    <!-- 全局确认弹层：供各页面与 composable 的 useConfirmDialog() 统一挂载 -->
    <AppConfirmDialog
      :open="confirmDialog.open.value"
      :title="confirmDialog.title.value"
      :message="confirmDialog.message.value"
      :confirm-text="confirmDialog.confirmText.value"
      :cancel-text="confirmDialog.cancelText.value"
      @confirm="confirmDialog.confirm()"
      @cancel="confirmDialog.cancel()"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import {
  RouterLink,
  RouterView,
  useRoute,
  useRouter,
  type RouteLocationNormalizedLoaded,
} from 'vue-router'
import { Button, Input } from 'nanocat-ui'
import { useSettingsStore } from '@/stores/settings'
import { useAuthStore } from '@/stores/auth'
import { useModelCatalog } from '@/composables/useModelCatalog'
import BauhausBrandMark from '@/components/ui/BauhausBrandMark.vue'
import AppConfirmDialog from '@/components/ui/AppConfirmDialog.vue'
import ModalFooter from '@/components/ai/ModalFooter.vue'
import ModalHeader from '@/components/ai/ModalHeader.vue'
import ModalShell from '@/components/ai/ModalShell.vue'
import PageLoadingState from '@/components/ai/PageLoadingState.vue'
import ApiInfoModal from '@/components/shell/ApiInfoModal.vue'
import ReleaseNotesModal from '@/components/shell/ReleaseNotesModal.vue'
import { useAppVersion } from '@/composables/useAppVersion'
import { useChannels } from '@/composables/useChannels'
import { useConfirmDialog } from '@/composables/useConfirmDialog'
import { useToast } from '@/composables/useToast'
import { onForcedSessionCleanup, runWithForcedNavigationBypass } from '@/composables/useUnsavedGuard'
import { getBooleanPreference, preferenceKeys, setBooleanPreference } from '@/lib/preferences'
import { applyThemeMode, getStoredThemeMode, setStoredThemeMode, type ThemeMode } from '@/lib/theme'
import {
  CACHED_CONSOLE_VIEW_NAMES,
  getConsoleLoaderByNav,
  getPageByName,
  PRIMARY_NAV_PAGES,
  UTILITY_NAV_PAGES,
  type ConsolePageName,
  type PageDefinition,
} from '@/router/pages'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const settingsStore = useSettingsStore()
const toast = useToast()
const confirmDialog = useConfirmDialog()

const isSidebarOpen = ref(false)
const isSidebarCollapsed = ref(false)
const isApiInfoOpen = ref(false)
const isPasswordModalOpen = ref(false)
const isChangingPassword = ref(false)
const passwordForm = reactive({
  currentPassword: '',
  newPassword: '',
  confirmPassword: '',
})

const {
  isUpdateDialogOpen,
  isCheckingUpdate,
  releaseEntries,
  updateCheckMessage,
  currentVersionLabel,
  latestVersionLabel,
  versionButtonText,
  loadCurrentVersion,
  checkForUpdates,
  openUpdateDialog,
  openReleasePage,
} = useAppVersion()

const themeMode = ref<ThemeMode>(getStoredThemeMode())
const isRoutePending = ref(false)
const pendingRouteTitle = ref('')
const cachedRouteNames = [...CACHED_CONSOLE_VIEW_NAMES]
const cachedRouteMax = cachedRouteNames.length
const themeOptions: { label: string; value: ThemeMode }[] = [
  { label: '浅色', value: 'light' },
  { label: '深色', value: 'dark' },
  { label: '系统', value: 'system' },
]

const {
  imageModels: supportedImageModels,
  loadModelCatalog,
} = useModelCatalog(() => settingsStore.settings)
const { loadChannels } = useChannels()

function navLinkTarget(page: PageDefinition) {
  if (page.name === 'settings') {
    return { name: 'settings-basic' as const }
  }
  return { name: page.name }
}

function resolveShellKey(
  currentRoute: Pick<RouteLocationNormalizedLoaded, 'name' | 'path' | 'meta'>,
): string {
  const metaShellKey = typeof currentRoute.meta?.shellKey === 'string' ? currentRoute.meta.shellKey : ''
  if (metaShellKey) return metaShellKey
  const page = getPageByName(currentRoute.name)
  if (page?.shellKey) return page.shellKey
  return String(currentRoute.name || currentRoute.path)
}

function resolvePageTitle(
  target: { name?: unknown; meta?: Record<string, unknown> },
  fallback = '概览中心',
): string {
  const metaTitle = target.meta?.pageTitle
  if (typeof metaTitle === 'string' && metaTitle) {
    return metaTitle
  }
  const page = getPageByName(target.name)
  if (page?.pageTitle) {
    return page.pageTitle
  }
  return fallback
}

const currentPageTitle = computed(() => resolvePageTitle(route, '概览中心'))

const isSidebarRail = computed(() => isSidebarCollapsed.value)
const sidebarStyle = computed(() => ({
  '--sidebar-width': isSidebarRail.value ? '4rem' : '16rem',
}))

const navItemBaseClass = computed(() => isSidebarRail.value ? 'px-2 justify-center gap-0' : 'px-2.5 gap-3')

const activeParentNav = computed<ConsolePageName | ''>(() => {
  const metaParent = route.meta?.parentNav
  if (typeof metaParent === 'string' && metaParent) {
    return metaParent as ConsolePageName
  }
  const page = getPageByName(route.name)
  return page?.parentNav || ''
})

const isNavActive = (navName: ConsolePageName) => activeParentNav.value === navName

const navItemClass = (navName: ConsolePageName) => {
  const base = navItemBaseClass.value
  if (isNavActive(navName)) {
    return `${base} nav-item--active rounded-sm border-y-transparent border-r-transparent bg-[color-mix(in_srgb,var(--bauhaus-blue)_12%,transparent)] font-semibold text-foreground`
  }
  return `${base} rounded-sm border-transparent text-muted-foreground hover:bg-secondary hover:text-foreground`
}

const navIconClass = (navName: ConsolePageName) => {
  if (isNavActive(navName)) {
    return 'border-[var(--bauhaus-blue)] bg-[var(--bauhaus-blue)] text-white'
  }
  return 'border-border bg-card text-muted-foreground group-hover:border-foreground/28 group-hover:text-foreground'
}

// 业务接口展示维持对外 `/v1` 原契约，不把管理台挂载子路径混入 `/v1` 业务地址。
const apiBaseUrl = computed(() => {
  const configured = String(settingsStore.settings?.basic?.base_url || '').trim()
  if (configured) return configured.replace(/\/+$/, '')
  const envApi = String(import.meta.env.VITE_API_URL || '').trim()
  if (envApi && /^https?:\/\//i.test(envApi)) {
    return envApi.replace(/\/+$/, '')
  }
  return window.location.origin.replace(/\/+$/, '')
})

const apiSdkUrl = computed(() => `${apiBaseUrl.value}/v1`)
const themeButtonText = computed(() => themeOptions.find((option) => option.value === themeMode.value)?.label || '系统')
const themeButtonTitle = computed(() => `当前主题：${themeButtonText.value}，点击切换`)
const routePendingText = computed(() => `正在打开${pendingRouteTitle.value || currentPageTitle.value}`)

let systemThemeMedia: MediaQueryList | null = null
let routePendingTimer: number | null = null
let stopRoutePendingBeforeEach: (() => void) | null = null
let stopRoutePendingAfterEach: (() => void) | null = null
let stopRoutePendingError: (() => void) | null = null
let removeForcedCleanupListener: (() => void) | null = null
const prefetchedNavNames = new Set<ConsolePageName>()

watch(
  () => route.path,
  () => {
    isSidebarOpen.value = false
  },
)

watch(isSidebarOpen, (open) => {
  if (typeof document === 'undefined') return
  document.body.style.overflow = open ? 'hidden' : ''
})

isSidebarCollapsed.value = getBooleanPreference(preferenceKeys.sidebarCollapsed, false)

watch(isSidebarCollapsed, (value) => {
  setBooleanPreference(preferenceKeys.sidebarCollapsed, value)
})

function handleSidebarEscape(event: KeyboardEvent) {
  if (event.key === 'Escape' && isSidebarOpen.value) {
    isSidebarOpen.value = false
  }
}

function refreshPage() {
  window.location.reload()
}

async function handleLogout() {
  if (authStore.isLoggingOut) return
  await runWithForcedNavigationBypass(async () => {
    await authStore.logout()
    await router.replace({ name: 'login' })
  })
}

async function openApiInfo() {
  isApiInfoOpen.value = true
  if (!settingsStore.settings && !settingsStore.isLoading) {
    await settingsStore.loadSettings()
  }
  await loadModelCatalog()
}

function clearPasswordForm() {
  passwordForm.currentPassword = ''
  passwordForm.newPassword = ''
  passwordForm.confirmPassword = ''
}

function openPasswordModal() {
  clearPasswordForm()
  isPasswordModalOpen.value = true
}

function closePasswordModal() {
  if (isChangingPassword.value) return
  clearPasswordForm()
  isPasswordModalOpen.value = false
}

async function submitPasswordChange() {
  const current = passwordForm.currentPassword
  const next = passwordForm.newPassword
  const confirm = passwordForm.confirmPassword
  if (!current || !next) return
  if (next.length < 8) {
    toast.error('新管理员密码长度至少为 8 位。')
    return
  }
  if (next !== confirm) {
    toast.error('两次输入的新密码不一致。')
    return
  }
  if (next === current) {
    toast.error('新管理员密码不能与当前密码相同。')
    return
  }

  isChangingPassword.value = true
  try {
    await authStore.changePassword(current, next)
    isPasswordModalOpen.value = false
    clearPasswordForm()
    toast.success('管理员密码已更新，请使用新密码重新登录。')
    await runWithForcedNavigationBypass(async () => {
      await router.replace({ name: 'login' })
    })
  } catch (error: any) {
    toast.error(error?.message || '修改管理员密码失败。')
  } finally {
    isChangingPassword.value = false
  }
}

function setThemeMode(mode: ThemeMode) {
  themeMode.value = mode
  setStoredThemeMode(mode)
}

function cycleThemeMode() {
  const index = themeOptions.findIndex((option) => option.value === themeMode.value)
  const next = themeOptions[(index + 1) % themeOptions.length]
  setThemeMode(next.value)
}

function handleSystemThemeChange() {
  if (themeMode.value === 'system') {
    applyThemeMode(themeMode.value)
  }
}

function setupSystemThemeListener() {
  if (typeof window === 'undefined') return
  systemThemeMedia = window.matchMedia('(prefers-color-scheme: dark)')
  systemThemeMedia.addEventListener('change', handleSystemThemeChange)
}

function prefetchNavView(navName: ConsolePageName) {
  const loader = getConsoleLoaderByNav(navName)
  if (!loader || prefetchedNavNames.has(navName)) return
  prefetchedNavNames.add(navName)
  void loader().catch(() => {
    prefetchedNavNames.delete(navName)
  })
}

function handleNavClick() {
  isSidebarOpen.value = false
}

function stopRoutePending() {
  if (routePendingTimer !== null) {
    window.clearTimeout(routePendingTimer)
    routePendingTimer = null
  }
  isRoutePending.value = false
}

function startRoutePending(title: string) {
  stopRoutePending()
  pendingRouteTitle.value = title
  routePendingTimer = window.setTimeout(() => {
    isRoutePending.value = true
  }, 120)
}

function setupRoutePendingGuards() {
  stopRoutePendingBeforeEach = router.beforeEach((to, from) => {
    // 仅在跨顶层外壳视图切换时亮起进度条，避免同页翻页或设置/密钥 onBeforeRouteUpdate 未保存确认期间进度条误亮空转
    if (resolveShellKey(to) !== resolveShellKey(from)) {
      startRoutePending(resolvePageTitle(to, '页面'))
    }
    return true
  })
  stopRoutePendingAfterEach = router.afterEach(() => {
    stopRoutePending()
  })
  stopRoutePendingError = router.onError(() => {
    stopRoutePending()
  })
}

function teardownRoutePendingGuards() {
  stopRoutePendingBeforeEach?.()
  stopRoutePendingAfterEach?.()
  stopRoutePendingError?.()
  stopRoutePendingBeforeEach = null
  stopRoutePendingAfterEach = null
  stopRoutePendingError = null
  stopRoutePending()
}

onMounted(() => {
  applyThemeMode(themeMode.value)
  setupSystemThemeListener()
  setupRoutePendingGuards()
  removeForcedCleanupListener = onForcedSessionCleanup(() => {
    isPasswordModalOpen.value = false
    isApiInfoOpen.value = false
    isSidebarOpen.value = false
    clearPasswordForm()
    stopRoutePending()
  })
  document.addEventListener('keydown', handleSidebarEscape)
  void loadCurrentVersion()
  if (authStore.isLoggedIn) {
    void loadChannels()
  }
})

onBeforeUnmount(() => {
  confirmDialog.cancel(true)
  removeForcedCleanupListener?.()
  removeForcedCleanupListener = null
  systemThemeMedia?.removeEventListener('change', handleSystemThemeChange)
  systemThemeMedia = null
  document.removeEventListener('keydown', handleSidebarEscape)
  document.body.style.overflow = ''
  teardownRoutePendingGuards()
})
</script>

<style scoped>
.route-view-content {
  min-width: 0;
}

.shell-sidebar {
  padding-top: env(safe-area-inset-top, 0px);
  padding-bottom: env(safe-area-inset-bottom, 0px);
  padding-left: env(safe-area-inset-left, 0px);
}

.shell-header {
  padding-top: max(0.75rem, env(safe-area-inset-top, 0px));
  padding-right: max(0.75rem, env(safe-area-inset-right, 0px));
}

.shell-header-icon-btn {
  min-width: 2.25rem;
  width: 2.25rem;
  height: 2.25rem;
  padding: 0;
}

@media (min-width: 640px) {
  .shell-header {
    padding-top: max(1rem, env(safe-area-inset-top, 0px));
    padding-right: max(1rem, env(safe-area-inset-right, 0px));
  }

  .shell-header-icon-btn {
    min-width: 2.5rem;
    width: 2.5rem;
    height: 2.5rem;
  }
}

@media (min-width: 1024px) {
  .shell-header {
    padding-top: max(1.25rem, env(safe-area-inset-top, 0px));
    padding-right: max(2.5rem, env(safe-area-inset-right, 0px));
  }
}

.group {
  position: relative;
}

.group::before {
  content: '';
  position: absolute;
  left: 0;
  top: 50%;
  height: 0;
  width: 4px;
  border-radius: 0 var(--radius) var(--radius) 0;
  background: var(--bauhaus-blue);
  transform: translateY(-50%) scaleY(0.3);
  opacity: 0;
  transition: height 0.22s cubic-bezier(0.22, 1, 0.36, 1),
    transform 0.22s cubic-bezier(0.22, 1, 0.36, 1),
    opacity 0.18s ease;
}

.group.nav-item--active::before {
  height: 62%;
  transform: translateY(-50%) scaleY(1);
  opacity: 1;
}

.group .nav-icon {
  transform: translateX(0) scale(1);
}

.group.nav-item--active {
  transition: background-color 0.22s ease, color 0.18s ease;
}

.group.nav-item--active .nav-icon {
  transform: scale(1.04);
  box-shadow: 2px 2px 0 0 var(--bauhaus-ink);
  animation: nav-icon-pop 0.26s cubic-bezier(0.34, 1.56, 0.64, 1);
}

html[data-theme='dark'] .group.nav-item--active .nav-icon {
  box-shadow: 0 2px 6px rgba(0, 0, 0, 0.5);
}

.group.nav-item--active .nav-label {
  transform: translateX(2px);
}

.group:not(.nav-item--active):hover .nav-icon {
  transform: translateX(1px);
  transition: transform 0.18s ease;
}

@keyframes nav-icon-pop {
  0% {
    transform: scale(0.82);
  }
  60% {
    transform: scale(1.08);
  }
  100% {
    transform: scale(1.04);
  }
}

@media (prefers-reduced-motion: reduce) {
  .group::before,
  .group.nav-item--active .nav-icon,
  .group.nav-item--active .nav-label,
  .group:not(.nav-item--active):hover .nav-icon {
    transition: none;
    animation: none;
    transform: none;
  }
}

.route-pending-bar {
  position: absolute;
  top: 0;
  left: 0;
  right: 0;
  z-index: 80;
  height: 2px;
  overflow: hidden;
  background: hsl(var(--primary) / 0.16);
  pointer-events: none;
}

.route-pending-bar::after {
  display: block;
  width: 100%;
  height: 100%;
  content: '';
  background: hsl(var(--primary));
  box-shadow: 0 0 14px hsl(var(--primary) / 0.3);
  animation: route-pending-pulse 0.9s ease-in-out infinite alternate;
}

@keyframes route-pending-pulse {
  from { opacity: 0.36; }
  to { opacity: 1; }
}
</style>

<template>
  <div class="setup-page min-h-[100dvh] px-4">
    <div class="setup-grid">
      <!-- 左：Bauhaus 视觉宣言（与登录页同源语言） -->
      <aside class="setup-manifesto" aria-hidden="true">
        <div class="setup-manifesto__block setup-manifesto__block--blue" />
        <div class="setup-manifesto__block setup-manifesto__block--red" />
        <div class="setup-manifesto__block setup-manifesto__block--yellow" />
        <div class="setup-manifesto__block setup-manifesto__block--ink" />
        <p class="setup-manifesto__word">FIRST</p>
        <p class="setup-manifesto__word setup-manifesto__word--offset">LAUNCH</p>
        <p class="setup-manifesto__word">READY</p>
      </aside>

      <!-- 右：单页安装卡片 -->
      <div class="setup-card w-full max-w-lg overflow-hidden border-2 border-[var(--bauhaus-ink)] bg-card">
        <div class="grid h-2 grid-cols-3" aria-hidden="true">
          <span class="bg-[var(--bauhaus-blue)]" />
          <span class="bg-[var(--bauhaus-red)]" />
          <span class="bg-[var(--bauhaus-yellow)]" />
        </div>

        <div class="p-8 sm:p-10">
          <div class="mb-6 flex items-center gap-4">
            <BauhausBrandMark :size="48" root-class="text-foreground shrink-0" />
            <div class="min-w-0">
              <p class="bh-kicker">First-Time Setup</p>
              <h1 class="mt-1 text-2xl font-bold tracking-tight text-foreground sm:text-3xl">
                欢迎使用 JoveMage
              </h1>
            </div>
          </div>

          <p class="text-sm text-[var(--bauhaus-grey)]">
            设置管理员密码即可完成初始化，默认使用开箱即用的 SQLite 数据库。
          </p>

          <!-- 安装中途中断锁定横幅：已落盘管理员凭据禁止网页覆写，引导重启自动续办或检查数据库 -->
          <div
            v-if="authStore.setupInterrupted"
            role="alert"
            class="setup-alert mt-5 space-y-3 border-2 px-4 py-3.5 text-xs leading-relaxed"
          >
            <p class="font-semibold">
              首次安装在中途中断，当前实例已锁定以保护已写入的管理员凭据。
            </p>
            <p>
              系统不会允许通过网页覆盖已写入配置；请检查目标数据库连通性与磁盘权限后重启 JoveMage，服务将自动续办未完成的同一次安装。
            </p>
            <Button
              type="button"
              size="sm"
              variant="secondary"
              :disabled="isRechecking"
              @click="handleRecheck"
            >
              {{ isRechecking ? '正在检测状态...' : '重新检测安装状态' }}
            </Button>
          </div>

          <!-- 错误反馈横幅：连接失败或参数错误时留在当前页供直接修改重试 -->
          <div
            v-else-if="errorMessage"
            role="alert"
            class="setup-alert mt-5 border-2 px-3.5 py-2.5 text-xs leading-relaxed"
          >
            {{ errorMessage }}
          </div>

          <form v-if="!authStore.setupInterrupted" class="mt-6 space-y-5" @submit.prevent="handleSubmit">
            <div class="space-y-2">
              <label for="setup-admin-password" class="ui-field-label">
                设置管理员密码
              </label>
              <Input
                id="setup-admin-password"
                v-model="adminPassword"
                type="password"
                size="md"
                block
                autocomplete="new-password"
                placeholder="至少 8 位字符"
                :disabled="isSubmitting"
              />
            </div>

            <div class="space-y-2">
              <label for="setup-confirm-password" class="ui-field-label">
                确认管理员密码
              </label>
              <Input
                id="setup-confirm-password"
                v-model="confirmPassword"
                type="password"
                size="md"
                block
                autocomplete="new-password"
                placeholder="再次输入管理员密码"
                :disabled="isSubmitting"
              />
            </div>

            <!-- 数据库摘要行 + 可折叠高级设置 -->
            <div class="setup-db-box border border-border p-4">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <div class="min-w-0">
                  <div class="flex flex-wrap items-center gap-2">
                    <span class="text-xs font-semibold text-foreground">数据库</span>
                    <span class="setup-db-badge">
                      {{ backendLabel(selectedBackend) }}
                    </span>
                    <span
                      v-if="backendManagedByEnv || dsnManagedByEnv"
                      class="setup-env-badge"
                    >
                      环境变量管理
                    </span>
                  </div>
                  <p class="mt-1 text-xs text-[var(--bauhaus-grey)]">
                    <template v-if="dsnManagedByEnv">
                      数据库连接已由环境变量接管，敏感连接串不在此页面回显。
                    </template>
                    <template v-else-if="selectedBackend === 'sqlite'">
                      零外置依赖，自动保存在数据目录 jovemage.db。
                    </template>
                    <template v-else>
                      请填写已创建的全新空库连接信息，提交时自动检查并建表。
                    </template>
                  </p>
                </div>

                <button
                  v-if="canToggleAdvancedDB"
                  type="button"
                  class="setup-expand-btn"
                  :aria-expanded="showAdvancedDB"
                  :disabled="isSubmitting"
                  @click="showAdvancedDB = !showAdvancedDB"
                >
                  {{ showAdvancedDB ? '收起数据库设置 ▾' : '高级数据库设置 ▸' }}
                </button>
              </div>

              <!-- 展开区：三库切换 + MySQL / PostgreSQL 结构化连接字段 -->
              <div v-if="(showAdvancedDB || requiresExternalDBForm) && !dsnManagedByEnv" class="mt-4 space-y-4 border-t border-border pt-4">
                <div>
                  <span class="ui-field-label block">数据库类型</span>
                  <div class="ui-segmented grid grid-cols-3" role="radiogroup" aria-label="选择数据库类型">
                    <button
                      v-for="opt in backendOptions"
                      :key="opt.value"
                      type="button"
                      role="radio"
                      :aria-checked="selectedBackend === opt.value"
                      :disabled="isSubmitting || backendManagedByEnv"
                      class="ui-segmented-btn px-2 py-2"
                      :class="{ 'ui-segmented-btn-active': selectedBackend === opt.value }"
                      @click="selectBackend(opt.value)"
                    >
                      {{ opt.shortLabel }}
                    </button>
                  </div>
                  <p v-if="backendManagedByEnv" class="mt-1.5 text-xs text-[var(--bauhaus-grey)]">
                    此配置由环境变量 STORAGE_BACKEND 接管，不可在网页修改。
                  </p>
                </div>

                <template v-if="selectedBackend === 'mysql' || selectedBackend === 'postgres'">
                  <div class="grid grid-cols-1 gap-3 sm:grid-cols-3">
                    <div class="sm:col-span-2">
                      <label for="setup-db-host" class="ui-field-label">主机地址</label>
                      <Input
                        id="setup-db-host"
                        v-model="dbHost"
                        type="text"
                        size="md"
                        block
                        autocomplete="off"
                        placeholder="127.0.0.1"
                        :disabled="isSubmitting"
                      />
                    </div>
                    <div>
                      <label for="setup-db-port" class="ui-field-label">端口</label>
                      <Input
                        id="setup-db-port"
                        v-model="dbPort"
                        type="text"
                        inputmode="numeric"
                        size="md"
                        block
                        autocomplete="off"
                        :placeholder="selectedBackend === 'mysql' ? '3306' : '5432'"
                        :disabled="isSubmitting"
                      />
                    </div>
                  </div>

                  <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <div>
                      <label for="setup-db-name" class="ui-field-label">数据库名称</label>
                      <Input
                        id="setup-db-name"
                        v-model="dbName"
                        type="text"
                        size="md"
                        block
                        autocomplete="off"
                        placeholder="jovemage"
                        :disabled="isSubmitting"
                      />
                    </div>
                    <div>
                      <label for="setup-db-tls" class="ui-field-label">TLS / SSL 模式</label>
                      <select
                        id="setup-db-tls"
                        v-model="dbTlsMode"
                        class="ui-input-md setup-select w-full px-3 py-2 text-sm text-foreground"
                        :disabled="isSubmitting"
                      >
                        <option
                          v-for="item in tlsOptions"
                          :key="item.value"
                          :value="item.value"
                        >
                          {{ item.label }}
                        </option>
                      </select>
                    </div>
                  </div>

                  <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <div>
                      <label for="setup-db-user" class="ui-field-label">用户名</label>
                      <Input
                        id="setup-db-user"
                        v-model="dbUsername"
                        type="text"
                        size="md"
                        block
                        autocomplete="off"
                        :placeholder="selectedBackend === 'mysql' ? 'root' : 'postgres'"
                        :disabled="isSubmitting"
                      />
                    </div>
                    <div>
                      <label for="setup-db-pass" class="ui-field-label">密码</label>
                      <Input
                        id="setup-db-pass"
                        v-model="dbPassword"
                        type="password"
                        size="md"
                        block
                        autocomplete="new-password"
                        placeholder="数据库密码"
                        :disabled="isSubmitting"
                      />
                    </div>
                  </div>
                </template>
              </div>
            </div>

            <Button
              type="submit"
              size="md"
              variant="primary"
              block
              :disabled="isSubmitting || !canSubmit"
            >
              {{ isSubmitting ? '正在检查并初始化数据库...' : '完成安装' }}
            </Button>
          </form>

          <p class="mt-6 text-xs leading-relaxed text-[var(--bauhaus-grey)]">
            安全提示：未初始化实例如直接暴露公网，首个完成提交者将取得管理员权限；公网部署建议先在内网完成安装或通过环境变量预置管理员密码。
          </p>
        </div>

        <div class="flex items-end justify-end gap-0" aria-hidden="true">
          <span class="h-3 w-3 bg-[var(--bauhaus-blue)]" />
          <span class="h-3 w-3 bg-[var(--bauhaus-red)]" />
          <span class="h-3 w-3 bg-[var(--bauhaus-yellow)]" />
          <span class="h-3 w-3 bg-[var(--bauhaus-ink)]" />
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { Button, Input } from 'nanocat-ui'
import BauhausBrandMark from '@/components/ui/BauhausBrandMark.vue'
import { useToast } from '@/composables/useToast'
import { useAuthStore } from '@/stores/auth'
import type { SetupDatabaseBackend, SetupSubmitRequest } from '@/types/api'

const router = useRouter()
const authStore = useAuthStore()
const toast = useToast()

const adminPassword = ref('')
const confirmPassword = ref('')
const selectedBackend = ref<SetupDatabaseBackend>('sqlite')
const showAdvancedDB = ref(false)

const dbHost = ref('')
const dbPort = ref('')
const dbName = ref('')
const dbUsername = ref('')
const dbPassword = ref('')
const dbTlsMode = ref('')

const isSubmitting = ref(false)
const isRechecking = ref(false)
const errorMessage = ref('')

const backendOptions: Array<{ value: SetupDatabaseBackend; shortLabel: string }> = [
  { value: 'sqlite', shortLabel: 'SQLite' },
  { value: 'mysql', shortLabel: 'MySQL' },
  { value: 'postgres', shortLabel: 'PostgreSQL' },
]

const backendManagedByEnv = computed(() => Boolean(authStore.setupDatabase?.backend_managed_by_env))
const dsnManagedByEnv = computed(() => Boolean(authStore.setupDatabase?.dsn_managed_by_env))
const requiresExternalDBForm = computed(
  () => !dsnManagedByEnv.value && (selectedBackend.value === 'mysql' || selectedBackend.value === 'postgres'),
)
const canToggleAdvancedDB = computed(() => !dsnManagedByEnv.value && !requiresExternalDBForm.value)

const tlsOptions = computed(() => {
  if (selectedBackend.value === 'mysql') {
    return [
      { value: 'preferred', label: '优先加密（preferred）' },
      { value: 'false', label: '关闭 TLS（false）' },
      { value: 'skip-verify', label: '加密跳过证书校验（skip-verify）' },
      { value: 'true', label: '强制校验 CA（true）' },
    ]
  }
  return [
    { value: 'prefer', label: '优先加密（prefer）' },
    { value: 'disable', label: '关闭 SSL（disable）' },
    { value: 'require', label: '强制加密（require）' },
    { value: 'verify-ca', label: '校验 CA（verify-ca）' },
    { value: 'verify-full', label: '校验 CA 与域名（verify-full）' },
  ]
})

const canSubmit = computed(() => {
  if (!adminPassword.value || !confirmPassword.value) return false
  if (!dsnManagedByEnv.value && (selectedBackend.value === 'mysql' || selectedBackend.value === 'postgres')) {
    return Boolean(dbHost.value.trim() && dbName.value.trim() && dbUsername.value.trim())
  }
  return true
})

function backendLabel(backend: SetupDatabaseBackend) {
  if (backend === 'mysql') return 'MySQL'
  if (backend === 'postgres') return 'PostgreSQL'
  return 'SQLite（推荐）'
}

function selectBackend(next: SetupDatabaseBackend) {
  if (backendManagedByEnv.value) return
  selectedBackend.value = next
  errorMessage.value = ''
  if (next === 'mysql') {
    showAdvancedDB.value = true
    if (!dbPort.value || dbPort.value === '5432') dbPort.value = '3306'
    if (!dbTlsMode.value || !['preferred', 'false', 'skip-verify', 'true'].includes(dbTlsMode.value)) {
      dbTlsMode.value = 'preferred'
    }
  } else if (next === 'postgres') {
    showAdvancedDB.value = true
    if (!dbPort.value || dbPort.value === '3306') dbPort.value = '5432'
    if (!dbTlsMode.value || !['prefer', 'disable', 'require', 'verify-ca', 'verify-full'].includes(dbTlsMode.value)) {
      dbTlsMode.value = 'prefer'
    }
  }
}

function syncFromSetupDatabase() {
  const dbInfo = authStore.setupDatabase
  if (!dbInfo) return
  selectedBackend.value = dbInfo.backend || 'sqlite'
  if (selectedBackend.value === 'mysql') {
    dbPort.value = '3306'
    dbTlsMode.value = 'preferred'
    showAdvancedDB.value = !dbInfo.dsn_managed_by_env
  } else if (selectedBackend.value === 'postgres') {
    dbPort.value = '5432'
    dbTlsMode.value = 'prefer'
    showAdvancedDB.value = !dbInfo.dsn_managed_by_env
  }
}

// 在挂载前即按路由守卫已写入的 setupDatabase 同步初值，消除首帧 SQLite 闪烁（N-3）。
syncFromSetupDatabase()

onMounted(async () => {
  if (!authStore.setupChecked) {
    await authStore.checkSetup(false)
    syncFromSetupDatabase()
  }
  if (!authStore.needsSetup && !authStore.setupInterrupted) {
    await router.replace({ name: 'login' })
  }
})

async function handleRecheck() {
  isRechecking.value = true
  try {
    await authStore.checkSetup(true)
    if (!authStore.needsSetup && !authStore.setupInterrupted) {
      await router.replace({ name: 'login' })
      return
    }
    syncFromSetupDatabase()
  } finally {
    isRechecking.value = false
  }
}

async function handleSubmit() {
  errorMessage.value = ''
  const pw = adminPassword.value
  const confirm = confirmPassword.value

  if (pw.trim().length < 8) {
    errorMessage.value = '管理员密码长度至少为 8 位，且不能为空白。'
    return
  }
  if (pw !== confirm) {
    errorMessage.value = '两次输入的管理员密码不一致，请核对后重试。'
    return
  }

  const payload: SetupSubmitRequest = {
    admin_password: pw,
    confirm_password: confirm,
  }

  if (!dsnManagedByEnv.value) {
    if (selectedBackend.value === 'sqlite') {
      payload.database = { backend: 'sqlite' }
    } else {
      const parsedPort = Number(dbPort.value.trim() || (selectedBackend.value === 'mysql' ? '3306' : '5432'))
      if (!Number.isInteger(parsedPort) || parsedPort < 1 || parsedPort > 65535) {
        errorMessage.value = '数据库端口必须是 1 到 65535 之间的整数。'
        return
      }
      payload.database = {
        backend: selectedBackend.value,
        host: dbHost.value.trim(),
        port: parsedPort,
        database: dbName.value.trim(),
        username: dbUsername.value.trim(),
        password: dbPassword.value,
        tls_mode: dbTlsMode.value,
      }
    }
  }

  isSubmitting.value = true
  try {
    await authStore.completeSetup(payload)
    adminPassword.value = ''
    confirmPassword.value = ''
    dbPassword.value = ''
    toast.success('安装完成，请使用刚设置的管理员密码登录。')
    await router.replace({ name: 'login' })
  } catch (error: any) {
    if (error?.code === 'already_installed') {
      toast.info('实例已完成安装，正在前往登录页面。')
      await authStore.checkSetup(true)
      await router.replace({ name: 'login' })
      return
    }
    if (error?.code === 'setup_interrupted') {
      await authStore.checkSetup(true)
      errorMessage.value = error?.message || '安装中途中断，请重启服务自动续办。'
      return
    }
    errorMessage.value = error?.message || '初始化失败，请检查配置并重试。'
  } finally {
    isSubmitting.value = false
  }
}
</script>

<style scoped>
.setup-page {
  background-color: var(--bauhaus-paper, #fdfbf7);
  background-image: var(--paper-dots, radial-gradient(#c9c2b4 1px, transparent 1px));
  background-size: 24px 24px;
  background-attachment: fixed;
}

.setup-grid {
  display: grid;
  min-height: 100dvh;
  place-items: center;
  gap: 2.5rem;
  padding: 2rem 0;
}

@media (min-width: 1024px) {
  .setup-grid {
    grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
    gap: 0;
    place-items: stretch;
    padding: 0;
  }

  .setup-card {
    align-self: center;
    justify-self: start;
    margin-left: 8%;
  }
}

.setup-manifesto {
  display: none;
}

@media (min-width: 1024px) {
  .setup-manifesto {
    display: grid;
    grid-template-columns: 1fr 1fr;
    grid-template-rows: 1fr 1fr auto auto auto;
    gap: 8px;
    padding: 12% 10% 12% 14%;
    background: var(--bauhaus-ink, #2d2d2d);
    color: var(--bauhaus-paper, #fdfbf7);
    min-height: 100dvh;
  }
}

.setup-manifesto__block {
  min-height: 0;
}

.setup-manifesto__block--blue {
  background: var(--bauhaus-blue, #2d5da1);
  grid-column: 1;
  grid-row: 1;
}

.setup-manifesto__block--red {
  background: var(--bauhaus-red, #ff4d4d);
  grid-column: 2;
  grid-row: 1 / span 2;
  clip-path: polygon(0 0, 100% 0, 100% 100%, 0 70%);
}

.setup-manifesto__block--yellow {
  background: var(--bauhaus-yellow, #fff9c4);
  grid-column: 1;
  grid-row: 2;
  border-radius: 50%;
  aspect-ratio: 1;
  width: 70%;
  justify-self: start;
  align-self: end;
  border: 2px solid var(--bauhaus-ink, #2d2d2d);
}

.setup-manifesto__block--ink {
  background: var(--bauhaus-paper, #fdfbf7);
  grid-column: 1 / span 2;
  height: 8px;
  align-self: end;
  margin-top: 1rem;
}

.setup-manifesto__word {
  grid-column: 1 / span 2;
  font-family: var(--font-display);
  font-size: clamp(2rem, 4vw, 3.25rem);
  font-weight: 700;
  letter-spacing: -0.04em;
  line-height: 0.95;
  margin: 0;
}

.setup-manifesto__word--offset {
  color: var(--bauhaus-postit);
  padding-left: 12%;
}

.setup-card {
  border-radius: var(--radius);
  box-shadow: none;
}

.setup-db-box {
  background: hsl(var(--secondary) / 0.55);
  border-radius: var(--radius);
}

.setup-db-badge {
  display: inline-flex;
  align-items: center;
  padding: 0.125rem 0.5rem;
  font-size: 0.75rem;
  font-weight: 600;
  background: hsl(var(--tone-info-bg));
  color: hsl(var(--tone-info-foreground));
  border: 1px solid hsl(var(--tone-info-border));
  border-radius: var(--radius);
}

.setup-env-badge {
  display: inline-flex;
  align-items: center;
  padding: 0.125rem 0.5rem;
  font-size: 0.6875rem;
  font-weight: 600;
  background: hsl(var(--tone-warning-bg));
  color: hsl(var(--tone-warning-foreground));
  border: 1px solid hsl(var(--tone-warning-border));
  border-radius: var(--radius);
}

.setup-expand-btn {
  font-size: 0.75rem;
  font-weight: 600;
  color: var(--bauhaus-blue);
  background: transparent;
  border: none;
  padding: 0.25rem 0;
  cursor: pointer;
  white-space: nowrap;
}

.setup-expand-btn:hover:not(:disabled) {
  text-decoration: underline;
  text-underline-offset: 3px;
}

.setup-alert {
  border-color: hsl(var(--tone-error-border));
  background: hsl(var(--tone-error-bg));
  color: hsl(var(--tone-error-foreground));
  border-radius: var(--radius);
}

.setup-select {
  height: 2.5rem;
}

html[data-theme='dark'] .setup-page {
  background-color: var(--bauhaus-paper);
  background-image:
    linear-gradient(to right, rgba(250, 250, 250, 0.04) 1px, transparent 1px),
    linear-gradient(to bottom, rgba(250, 250, 250, 0.04) 1px, transparent 1px);
}

html[data-theme='dark'] .setup-card {
  border-color: hsl(var(--border));
}
</style>

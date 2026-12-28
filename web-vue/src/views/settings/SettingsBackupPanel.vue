<template>
  <div class="space-y-4">
    <!-- 同版本跨库逻辑备份与恢复（jovemage-v3 / Q1-Q5） -->
    <FormSection
      collapsible
      icon="mdi:archive-check-outline"
      title="逻辑备份归档与跨库安全恢复"
      subtitle="采用 jovemage-v3 应用层逻辑归档格式，支持 SQLite / MySQL / PostgreSQL 同版本任意方向恢复、可选包含本地原图与独立密码流式加密（age），原地覆盖恢复自动进入维护模式并创建恢复前安全快照。"
    >
      <div class="settings-block-stack">
        <section class="settings-block">
          <header class="settings-block__header">
            <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:package-variant-closed" /></span>
            <div class="settings-block__headtext">
              <p class="settings-block__title">创建与管理备份（格式：{{ formatVersion }}）</p>
              <p class="settings-block__desc">备份仅导出业务配置与数据库记录（及可选原图），绝不含源数据库连接串、安装身份与管理员会话。</p>
            </div>
          </header>

          <!-- Q2 + Q3 创建选项 -->
          <div v-if="isLogicMode" class="mb-3 space-y-3 rounded-sm border border-border bg-muted/20 p-3">
            <div class="settings-check-grid">
              <div class="settings-check-item">
                <div class="settings-check-control">
                  <Checkbox v-model="createForm.includeImages">包含本地图片原文件（完整备份）</Checkbox>
                </div>
              </div>
              <div class="settings-check-item">
                <div class="settings-check-control">
                  <Checkbox v-model="createForm.encrypt">使用密码加密备份（独立密码，默认关闭）</Checkbox>
                </div>
              </div>
            </div>

            <p v-if="!createForm.encrypt" class="text-xs text-amber-600 dark:text-amber-400">
              提示：备份包含上游账号凭据、应用 API Key 与代理密码等敏感内容。如需上传至外部存储或跨服务器迁移，建议开启密码加密。
            </p>

            <div v-else class="space-y-2">
              <div class="grid grid-cols-1 gap-3 md:grid-cols-2">
                <FormField label="备份密码">
                  <Input
                    v-model="createForm.passphrase"
                    type="password"
                    autocomplete="new-password"
                    block
                    placeholder="请输入独立备份密码"
                    :disabled="backupBusy === 'create'"
                  />
                </FormField>
                <FormField label="确认备份密码">
                  <Input
                    v-model="createForm.confirmPassphrase"
                    type="password"
                    autocomplete="new-password"
                    block
                    placeholder="请再次输入备份密码"
                    :disabled="backupBusy === 'create'"
                  />
                </FormField>
              </div>
              <p class="text-xs text-amber-600 dark:text-amber-400">
                安全提示：备份密码独立于管理员登录密码，系统绝不保存、记录或回显；密码遗失后将无法解密恢复该加密备份。
              </p>
            </div>
          </div>

          <div class="flex flex-wrap items-center gap-2">
            <Button
              size="sm"
              variant="primary"
              :disabled="Boolean(backupBusy)"
              @click="createLocalBackupNow"
            >
              {{ backupBusy === 'create' ? '正在打包归档...' : '创建备份' }}
            </Button>
            <Button
              v-if="isLogicMode"
              size="sm"
              variant="outline"
              :disabled="Boolean(backupBusy)"
              @click="triggerUploadPicker"
            >
              {{ backupBusy === 'upload' ? '上传中...' : '上传备份文件' }}
            </Button>
            <input
              ref="uploadInputRef"
              type="file"
              accept=".zip,.age,.zip.age"
              class="hidden"
              @change="handleBackupFileSelected"
            />
            <Button
              size="sm"
              variant="outline"
              :disabled="backupLoading"
              @click="loadBackups"
            >
              {{ backupLoading ? '刷新中...' : '刷新备份列表' }}
            </Button>
          </div>

          <div v-if="lastRestoreResult" class="settings-result-box mt-3 space-y-1">
            <p class="settings-tone-ok font-medium">
              归档 {{ lastRestoreResult.backup_id }} 已恢复完成（{{ lastRestoreResult.was_blank_target ? '空白实例导入' : '原地覆盖恢复' }}）
            </p>
            <p class="text-xs text-muted-foreground">
              格式：{{ lastRestoreResult.format_version }}
              <template v-if="lastRestoreResult.source_backend && lastRestoreResult.target_backend">
                · 数据库：{{ formatBackendLabel(lastRestoreResult.source_backend) }} → {{ formatBackendLabel(lastRestoreResult.target_backend) }}
              </template>
              <template v-if="typeof lastRestoreResult.local_images_available === 'number'">
                · 本地原图可用 {{ lastRestoreResult.local_images_available }} / 缺失 {{ lastRestoreResult.local_images_missing ?? 0 }}
              </template>
            </p>
            <p v-if="lastRestoreResult.safety_snapshot_file" class="text-xs text-muted-foreground">
              恢复前安全快照已保留：{{ lastRestoreResult.safety_snapshot_file }}（误恢复时可直接使用该快照回退）
            </p>
          </div>

          <div v-if="backupLoading && backupItems.length === 0" class="mt-3 text-xs text-muted-foreground">
            正在读取备份归档列表...
          </div>
          <StateBlock
            v-else-if="backupItems.length === 0"
            compact
            dashed
            class="mt-3"
            title="暂无备份归档"
            description="点击「创建备份」立即导出当前实例业务数据，或上传来自其他同版本实例的 jovemage-v3 归档包。"
          />
          <div v-else class="mt-3 space-y-2">
            <div
              v-for="item in backupItems"
              :key="item.file_name || item.id"
              class="settings-list-row settings-list-row--lg md:flex-row md:items-center md:justify-between"
            >
              <div class="min-w-0">
                <div class="flex flex-wrap items-center gap-1.5">
                  <p class="truncate font-mono text-xs font-semibold text-foreground">{{ item.file_name || item.id }}</p>
                  <MetaChip size="xs">{{ item.format_version }}</MetaChip>
                  <MetaChip v-if="item.mode" size="xs" tone="muted">
                    {{ item.include_images || item.mode === 'full' ? '完整备份' : '仅业务数据' }}
                  </MetaChip>
                  <MetaChip v-if="item.encrypted" size="xs">已加密</MetaChip>
                  <MetaChip v-else-if="isLogicMode" size="xs" tone="muted">未加密</MetaChip>
                  <MetaChip v-if="item.is_safety_snapshot" size="xs">安全快照</MetaChip>
                  <MetaChip v-if="item.source_backend" size="xs" tone="muted">{{ formatBackendLabel(item.source_backend) }}</MetaChip>
                  <MetaChip v-if="item.app_version" size="xs" tone="muted">v{{ item.app_version }}</MetaChip>
                </div>
                <p class="mt-1 text-xs text-muted-foreground">
                  {{ formatBytes(item.size_bytes) }}
                  <template v-if="item.file_count"> · {{ item.file_count }} 个条目</template>
                  · {{ formatDateTime(item.created_at) }}
                </p>
                <p v-if="formatDomainCounts(item.domain_counts)" class="mt-0.5 text-[11px] text-muted-foreground">
                  {{ formatDomainCounts(item.domain_counts) }}
                </p>
                <p v-else-if="item.domains?.length" class="mt-0.5 text-[11px] text-muted-foreground">
                  数据域：{{ item.domains.join(' · ') }}
                </p>
              </div>
              <div class="flex shrink-0 items-center gap-2">
                <Button
                  v-if="isLogicMode"
                  size="xs"
                  variant="outline"
                  :disabled="Boolean(backupBusy)"
                  @click="downloadBackup(item)"
                >
                  下载
                </Button>
                <Button
                  size="xs"
                  variant="outline"
                  :disabled="Boolean(backupBusy)"
                  @click="openRestoreModal(item)"
                >
                  {{ isLogicMode ? '预检并恢复' : '恢复到新目录' }}
                </Button>
              </div>
            </div>
          </div>
        </section>
      </div>
    </FormSection>

    <!-- 远端 R2 备份配置项（随设置保存） -->
    <FormSection collapsible icon="mdi:cloud-sync-outline" title="远端 R2 备份配置" subtitle="配置定时备份参数与打包范围（保存系统设置后落盘）。">
      <div class="settings-block-stack">
        <section class="settings-block">
          <header class="settings-block__header">
            <div class="settings-block__headtext">
              <p class="settings-block__title">开关</p>
              <p class="settings-block__desc">定时任务与加密开关。</p>
            </div>
          </header>
          <div class="settings-check-grid">
            <div class="settings-check-item">
              <div class="settings-check-control">
                <Checkbox v-model="backup.enabled">启用定时备份</Checkbox>
              </div>
            </div>
            <div class="settings-check-item">
              <div class="settings-check-control">
                <Checkbox v-model="backup.encrypt">启用备份加密</Checkbox>
              </div>
            </div>
          </div>
        </section>

        <section class="settings-block">
          <header class="settings-block__header">
            <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:cloud-outline" /></span>
            <div class="settings-block__headtext">
              <p class="settings-block__title">R2 连接参数</p>
              <p class="settings-block__desc">账号、存储桶与轮转策略。</p>
            </div>
          </header>
          <div class="grid grid-cols-1 gap-3 md:grid-cols-2">
            <FormField label="Cloudflare Account ID">
              <Input v-model.trim="backup.account_id" block />
            </FormField>
            <FormField label="Bucket 名称">
              <Input v-model.trim="backup.bucket" block />
            </FormField>
            <FormField label="Access Key ID">
              <Input v-model.trim="backup.access_key_id" block />
            </FormField>
            <FormField label="Secret Access Key">
              <Input
                v-model="backup.secret_access_key"
                type="password"
                block
                :placeholder="backup.has_secret_access_key ? '已保存，留空沿用原密钥' : ''"
              />
            </FormField>
            <FormField label="备份前缀">
              <Input v-model.trim="backup.prefix" block placeholder="backups" />
            </FormField>
            <FormField label="保留份数">
              <Input
                :model-value="backupRotationKeepField.input.value"
                type="number"
                block
                @update:model-value="backupRotationKeepField.update"
              />
            </FormField>
            <FormField label="备份间隔（分钟）">
              <Input
                :model-value="backupIntervalMinutesField.input.value"
                type="number"
                block
                @update:model-value="backupIntervalMinutesField.update"
              />
            </FormField>
            <FormField label="加密口令">
              <Input
                v-model="backup.passphrase"
                type="password"
                block
                :placeholder="backup.has_passphrase ? '已保存，留空沿用原口令' : '留空'"
              />
            </FormField>
          </div>
        </section>

        <section class="settings-block">
          <header class="settings-block__header">
            <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:checkbox-multiple-marked-outline" /></span>
            <div class="settings-block__headtext">
              <p class="settings-block__title">备份内容范围</p>
              <p class="settings-block__desc">勾选需要包含在备份归档内的数据域。</p>
            </div>
          </header>
          <div class="settings-check-grid">
            <div
              v-for="item in backupIncludeOptions"
              :key="item.value"
              class="settings-check-item"
            >
              <div class="settings-check-control">
                <Checkbox v-model="backup.include[item.value]">{{ item.label }}</Checkbox>
              </div>
            </div>
          </div>
        </section>
      </div>
    </FormSection>

    <!-- 逻辑备份两步预检与恢复弹窗（jovemage-v3） -->
    <ModalShell
      :open="Boolean(restoreTarget)"
      max-width="38rem"
      :z-index="130"
      close-on-backdrop
      @close="closeRestoreModal"
    >
      <ModalHeader
        :title="isLogicMode ? '备份预检与安全恢复' : '恢复备份到新目标目录'"
        :subtitle="isLogicMode
          ? '先在隔离暂存区校验完整性与版本并展示影响范围；恢复保留当前实例的数据库连接、实例标识与管理员密码。'
          : '为保护正在运行的实例状态，恢复目标必须是全新的空目录，不可与当前活动数据目录、配置路径或备份目录重合。'"
        :close-disabled="backupBusy === 'restore' || backupBusy === 'inspect'"
        :bordered="false"
        @close="closeRestoreModal"
      />
      <ModalBody class="space-y-3">
        <div v-if="restoreTarget" class="rounded-sm border border-border bg-muted/25 px-3 py-2 text-xs">
          <p class="font-mono font-semibold text-foreground">{{ restoreTarget.file_name || restoreTarget.id }}</p>
          <p class="mt-1 text-muted-foreground">
            格式 {{ restoreTarget.format_version }} · {{ formatBytes(restoreTarget.size_bytes) }} · {{ formatDateTime(restoreTarget.created_at) }}
          </p>
        </div>

        <!-- jovemage-v3 两步预检与覆盖确认 -->
        <template v-if="isLogicMode">
          <FormField v-if="restoreTarget?.encrypted || !inspectPreview" label="备份解密密码（仅加密备份必填）">
            <Input
              v-model="restoreForm.passphrase"
              type="password"
              autocomplete="off"
              block
              :placeholder="restoreTarget?.encrypted ? '请输入创建该加密备份时设置的独立密码' : '未加密备份留空即可'"
              :disabled="backupBusy === 'inspect' || backupBusy === 'restore'"
            />
          </FormField>

          <div v-if="inspectError" class="rounded-sm border border-destructive/40 bg-destructive/10 px-3 py-2 text-xs text-destructive">
            {{ inspectError }}
          </div>

          <div v-if="inspectPreview" class="space-y-2.5 rounded-sm border border-border bg-muted/15 p-3 text-xs">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <span class="font-semibold text-foreground">预检摘要（校验通过）</span>
              <MetaChip size="xs">{{ inspectPreview.target_is_blank ? '空白实例导入' : '原地覆盖恢复' }}</MetaChip>
            </div>
            <div class="grid grid-cols-2 gap-1.5 text-muted-foreground">
              <span>备份时间：{{ formatDateTime(inspectPreview.manifest.created_at) }}</span>
              <span>来源数据库：{{ formatBackendLabel(inspectPreview.manifest.source_backend) }}</span>
              <span>内容模式：{{ inspectPreview.manifest.include_images ? '完整备份（含本地原图）' : '仅业务数据' }}</span>
              <span>应用版本：v{{ inspectPreview.manifest.app_version }}</span>
              <span class="col-span-2 font-mono text-[11px]">归档摘要：{{ inspectPreview.archive_sha256.slice(0, 24) }}...</span>
            </div>
            <p v-if="formatDomainCounts(inspectPreview.manifest.domain_counts)" class="text-[11px] text-muted-foreground">
              包含记录：{{ formatDomainCounts(inspectPreview.manifest.domain_counts) }}
            </p>
            <div v-if="inspectPreview.warnings?.length" class="space-y-1 rounded-sm border border-amber-500/35 bg-amber-500/10 p-2 text-amber-700 dark:text-amber-300">
              <p class="font-semibold">风险与回退提示：</p>
              <ul class="list-disc space-y-0.5 pl-4">
                <li v-for="(warn, idx) in inspectPreview.warnings" :key="idx">{{ warn }}</li>
              </ul>
            </div>
            <div v-if="!inspectPreview.target_is_blank" class="pt-1">
              <Checkbox v-model="restoreForm.confirmOverwrite" :disabled="backupBusy === 'restore'">
                我已核对备份摘要与影响范围，确认进入维护模式、自动创建恢复前安全快照并将业务数据完整回退至该备份时间点
              </Checkbox>
            </div>
          </div>
        </template>

        <!-- 旧版 jovemage-v2 兼容表单 -->
        <template v-else>
          <FormField label="新目标数据目录（必填）">
            <Input
              v-model.trim="restoreForm.targetDataDir"
              block
              root-class="font-mono"
              placeholder="例如：D:\jovemage-restored\data 或 /var/lib/jovemage-restored/data"
              :disabled="backupBusy === 'restore'"
            />
          </FormField>

          <FormField label="目标配置文件路径（可选）">
            <Input
              v-model.trim="restoreForm.targetConfigPath"
              block
              root-class="font-mono"
              placeholder="留空则默认写入目标数据目录下的 config.json"
              :disabled="backupBusy === 'restore'"
            />
          </FormField>
        </template>
      </ModalBody>
      <ModalFooter :bordered="false">
        <Button
          size="sm"
          variant="outline"
          :disabled="backupBusy === 'restore' || backupBusy === 'inspect'"
          @click="closeRestoreModal"
        >
          取消
        </Button>
        <template v-if="isLogicMode">
          <Button
            size="sm"
            variant="outline"
            :disabled="backupBusy === 'inspect' || backupBusy === 'restore'"
            @click="runInspectBackup"
          >
            {{ backupBusy === 'inspect' ? '预检校验中...' : (inspectPreview ? '重新预检' : '校验并预检') }}
          </Button>
          <Button
            size="sm"
            variant="primary"
            :disabled="!canSubmitLogicRestore"
            @click="submitRestoreBackup"
          >
            {{ backupBusy === 'restore' ? '正在执行恢复...' : '确认执行恢复' }}
          </Button>
        </template>
        <Button
          v-else
          size="sm"
          variant="primary"
          :disabled="backupBusy === 'restore' || !restoreForm.targetDataDir.trim()"
          @click="submitRestoreBackup"
        >
          {{ backupBusy === 'restore' ? '恢复中...' : '确认恢复到新目录' }}
        </Button>
      </ModalFooter>
    </ModalShell>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { Icon } from '@iconify/vue'
import { Button, Checkbox, FormField, Input } from 'nanocat-ui'
import {
  settingsApi,
  type LocalBackupInspectResponse,
  type LocalBackupRestoreResponse,
  type LocalBackupSummary,
} from '@/api/settings'
import FormSection from '@/components/ai/FormSection.vue'
import MetaChip from '@/components/ai/MetaChip.vue'
import ModalBody from '@/components/ai/ModalBody.vue'
import ModalFooter from '@/components/ai/ModalFooter.vue'
import ModalHeader from '@/components/ai/ModalHeader.vue'
import ModalShell from '@/components/ai/ModalShell.vue'
import StateBlock from '@/components/ai/StateBlock.vue'
import { useToast } from '@/composables/useToast'
import type { Settings } from '@/types/api'

type BackupSettings = NonNullable<Settings['backup']>

type NumberFieldBinding = {
  input: ReturnType<typeof ref<string>>
  update: (value: string) => void
}

const props = defineProps<{
  backup: BackupSettings
  requireSavedSettings?: (actionLabel: string) => boolean
}>()

const toast = useToast()

const backupBusy = ref('')
const backupLoading = ref(false)
const formatVersion = ref('jovemage-v3')
const backupMode = ref('logic')
const backupItems = ref<LocalBackupSummary[]>([])
const restoreTarget = ref<LocalBackupSummary | null>(null)
const inspectPreview = ref<LocalBackupInspectResponse | null>(null)
const inspectError = ref('')
const lastRestoreResult = ref<LocalBackupRestoreResponse | null>(null)
const uploadInputRef = ref<HTMLInputElement | null>(null)

const createForm = reactive({
  includeImages: false,
  encrypt: false,
  passphrase: '',
  confirmPassphrase: '',
})

const restoreForm = reactive({
  passphrase: '',
  confirmOverwrite: false,
  targetDataDir: '',
  targetConfigPath: '',
})

const isLogicMode = computed(() => backupMode.value === 'logic' || formatVersion.value === 'jovemage-v3')

const canSubmitLogicRestore = computed(() => {
  if (backupBusy.value === 'restore' || backupBusy.value === 'inspect') return false
  if (!inspectPreview.value) return false
  if (!inspectPreview.value.target_is_blank && !restoreForm.confirmOverwrite) return false
  return true
})

const backupIncludeOptions = [
  { value: 'config', label: '系统配置' },
  { value: 'logs', label: '调度与调用日志' },
  { value: 'dashboard_metrics', label: '概览统计' },
  { value: 'image_tasks', label: '图片任务记录' },
  { value: 'accounts_snapshot', label: '三渠道账号快照' },
  { value: 'auth_keys_snapshot', label: 'API 密钥快照' },
  { value: 'images', label: '图片文件目录' },
] as const

const DOMAIN_LABELS: Record<string, string> = {
  accounts: '账号',
  account_groups: '账号组',
  auth_keys: '密钥',
  image_tasks: '任务',
  channel_usage: '用量',
  gallery_items: '图库',
  gallery_tags: '标签',
  call_logs: '日志',
}

const numberValue = (value: unknown, fallback: number, min: number, max?: number): number => {
  const parsed = Number(value)
  const finite = Number.isFinite(parsed) ? parsed : fallback
  const bounded = Math.max(min, finite)
  return typeof max === 'number' ? Math.min(max, bounded) : bounded
}

const intValue = (value: unknown, fallback: number, min: number, max?: number): number => (
  Math.round(numberValue(value, fallback, min, max))
)

const createNumberField = (
  getter: () => number,
  setter: (value: number) => void,
  options: { integer?: boolean; min?: number; max?: number; fallback?: number } = {},
): NumberFieldBinding => {
  const input = ref('')

  watch(getter, (value) => {
    const next = String(value)
    if (input.value !== next) {
      input.value = next
    }
  }, { immediate: true })

  const update = (value: string) => {
    input.value = value
    const parsed = Number(value)
    if (value.trim() === '' || !Number.isFinite(parsed)) return
    const min = options.min ?? 0
    const fallback = options.fallback ?? getter()
    const next = options.integer
      ? intValue(parsed, fallback, min, options.max)
      : numberValue(parsed, fallback, min, options.max)
    setter(next)
  }

  return { input, update }
}

const backupIntervalMinutesField = createNumberField(
  () => props.backup.interval_minutes ?? 1440,
  (value) => { props.backup.interval_minutes = value },
  { integer: true, min: 1, fallback: 1440 },
)
const backupRotationKeepField = createNumberField(
  () => props.backup.rotation_keep ?? 10,
  (value) => { props.backup.rotation_keep = value },
  { integer: true, min: 0, fallback: 10 },
)

function formatBackendLabel(backend?: string) {
  const lower = String(backend || '').trim().toLowerCase()
  if (lower === 'sqlite') return 'SQLite'
  if (lower === 'mysql') return 'MySQL'
  if (lower === 'postgres' || lower === 'postgresql') return 'PostgreSQL'
  return backend || '-'
}

function formatDomainCounts(counts?: Record<string, number>) {
  if (!counts || typeof counts !== 'object') return ''
  const parts: string[] = []
  for (const [key, label] of Object.entries(DOMAIN_LABELS)) {
    const n = Number(counts[key] || 0)
    if (n > 0) parts.push(`${label} ${n}`)
  }
  return parts.join(' · ')
}

function formatBytes(value: unknown) {
  const bytes = Number(value) || 0
  if (bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  let size = bytes
  let unitIndex = 0
  while (size >= 1024 && unitIndex < units.length - 1) {
    size /= 1024
    unitIndex += 1
  }
  return `${size.toFixed(unitIndex === 0 ? 0 : 1)} ${units[unitIndex]}`
}

function formatDateTime(value: unknown) {
  const raw = String(value || '').trim()
  if (!raw) return '-'
  const parsed = new Date(raw)
  if (Number.isNaN(parsed.getTime())) return raw
  return new Intl.DateTimeFormat('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  }).format(parsed)
}

async function loadBackups() {
  backupLoading.value = true
  try {
    const response = await settingsApi.listBackups()
    backupItems.value = Array.isArray(response.items) ? response.items : []
    if (response.format_version) {
      formatVersion.value = response.format_version
    }
    backupMode.value = response.mode || (response.format_version === 'jovemage-v3' ? 'logic' : 'legacy')
  } catch (error: any) {
    backupItems.value = []
    toast.error(error?.message || '加载备份归档列表失败')
  } finally {
    backupLoading.value = false
  }
}

async function createLocalBackupNow() {
  if (props.requireSavedSettings && !props.requireSavedSettings('创建备份')) return

  if (isLogicMode.value && createForm.encrypt) {
    if (!createForm.passphrase.trim()) {
      toast.error('开启密码加密时必须填写非空备份密码')
      return
    }
    if (createForm.passphrase !== createForm.confirmPassphrase) {
      toast.error('两次输入的备份密码不一致')
      return
    }
  }

  backupBusy.value = 'create'
  try {
    const payload = isLogicMode.value
      ? {
          include_images: createForm.includeImages,
          encrypt: createForm.encrypt,
          ...(createForm.encrypt
            ? {
                passphrase: createForm.passphrase,
                confirm_passphrase: createForm.confirmPassphrase,
              }
            : {}),
        }
      : {}
    const response = await settingsApi.createBackup(payload)
    // 立即清空内存中的临时备份密码，不留存任何状态。
    createForm.passphrase = ''
    createForm.confirmPassphrase = ''
    toast.success(`备份已创建：${response.item?.file_name || response.item?.id || '成功'}`)
    await loadBackups()
  } catch (error: any) {
    toast.error(error?.message || '创建备份归档失败')
  } finally {
    backupBusy.value = ''
  }
}

function triggerUploadPicker() {
  uploadInputRef.value?.click()
}

async function handleBackupFileSelected(event: Event) {
  const input = event.target as HTMLInputElement | null
  const file = input?.files?.[0]
  if (input) input.value = ''
  if (!file) return

  backupBusy.value = 'upload'
  try {
    const response = await settingsApi.uploadBackup(file)
    toast.success(`备份已上传：${response.item?.file_name || file.name}`)
    await loadBackups()
    if (response.item) {
      openRestoreModal(response.item)
    }
  } catch (error: any) {
    toast.error(error?.message || '上传备份归档失败')
  } finally {
    backupBusy.value = ''
  }
}

function downloadBackup(item: LocalBackupSummary) {
  const target = item.file_name || item.id
  if (!target) return
  const link = document.createElement('a')
  link.href = settingsApi.backupDownloadUrl(target)
  link.download = item.file_name || `${item.id}.zip`
  document.body.appendChild(link)
  link.click()
  document.body.removeChild(link)
}

function openRestoreModal(item: LocalBackupSummary) {
  restoreTarget.value = item
  inspectPreview.value = null
  inspectError.value = ''
  restoreForm.passphrase = ''
  restoreForm.confirmOverwrite = false
  restoreForm.targetDataDir = ''
  restoreForm.targetConfigPath = ''
  if (isLogicMode.value && !item.encrypted) {
    void runInspectBackup()
  }
}

function closeRestoreModal() {
  if (backupBusy.value === 'restore' || backupBusy.value === 'inspect') return
  restoreTarget.value = null
  inspectPreview.value = null
  inspectError.value = ''
  restoreForm.passphrase = ''
  restoreForm.confirmOverwrite = false
}

async function runInspectBackup() {
  const target = restoreTarget.value
  if (!target) return
  inspectError.value = ''
  inspectPreview.value = null
  restoreForm.confirmOverwrite = false

  backupBusy.value = 'inspect'
  try {
    const preview = await settingsApi.inspectBackup({
      id: target.id,
      file_name: target.file_name,
      ...(restoreForm.passphrase ? { passphrase: restoreForm.passphrase } : {}),
    })
    inspectPreview.value = preview
  } catch (error: any) {
    inspectError.value = error?.message || '预检校验失败，请确认归档完整性或备份密码'
  } finally {
    backupBusy.value = ''
  }
}

async function submitRestoreBackup() {
  const target = restoreTarget.value
  if (!target) return

  if (isLogicMode.value) {
    const preview = inspectPreview.value
    if (!preview) {
      await runInspectBackup()
      return
    }
    if (!preview.target_is_blank && !restoreForm.confirmOverwrite) {
      toast.error('请先勾选确认原地覆盖提示')
      return
    }
    backupBusy.value = 'restore'
    try {
      const result = await settingsApi.restoreBackup({
        id: target.id,
        file_name: target.file_name,
        ...(restoreForm.passphrase ? { passphrase: restoreForm.passphrase } : {}),
        confirm_overwrite: !preview.target_is_blank ? restoreForm.confirmOverwrite : false,
        expected_archive_sha256: preview.archive_sha256,
        expected_instance_id: preview.target_instance_id,
      })
      lastRestoreResult.value = result
      restoreForm.passphrase = ''
      restoreForm.confirmOverwrite = false
      restoreTarget.value = null
      inspectPreview.value = null
      toast.success(`逻辑备份 ${result.backup_id} 恢复成功`)
      await loadBackups()
    } catch (error: any) {
      toast.error(error?.message || '执行备份恢复失败')
    } finally {
      backupBusy.value = ''
    }
    return
  }

  const targetDataDir = restoreForm.targetDataDir.trim()
  const targetConfigPath = restoreForm.targetConfigPath.trim()
  if (!targetDataDir) return

  backupBusy.value = 'restore'
  try {
    const result = await settingsApi.restoreBackup({
      id: target.id,
      file_name: target.file_name,
      target_data_dir: targetDataDir,
      ...(targetConfigPath ? { target_config_path: targetConfigPath } : {}),
    })
    lastRestoreResult.value = result
    restoreTarget.value = null
    toast.success(`备份已安全恢复至新目录（共 ${result.restored_files ?? 0} 个文件）`)
  } catch (error: any) {
    toast.error(error?.message || '恢复备份失败，请确认目标路径为空目录且未与当前运行目录重合')
  } finally {
    backupBusy.value = ''
  }
}

onMounted(() => {
  void loadBackups()
})
</script>

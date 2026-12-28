<template>
  <div class="space-y-4">
    <!-- 顶部标题与唯一保存入口 -->
    <div class="settings-page-head">
      <div class="settings-page-head__main">
        <span class="settings-page-head__icon" aria-hidden="true"><Icon icon="mdi:shield-lock-outline" /></span>
        <div class="min-w-0">
          <p class="ui-section-title">业务访问控制（IP / CIDR 与可信反向代理）</p>
          <p class="mt-1 text-xs text-muted-foreground">
            维护全局业务级 IP/CIDR 黑白名单与可信反向代理入口；使用独立接口与乐观版本控制，与普通系统设置互不影响。
          </p>
        </div>
      </div>

      <div class="flex flex-wrap items-center gap-2">
        <Button
          size="sm"
          variant="outline"
          :disabled="loadState === 'loading' || isSaving"
          @click="handleReloadClick"
        >
          {{ loadState === 'loading' ? '加载中...' : '刷新策略' }}
        </Button>
        <Button
          v-if="loadState === 'ready' && isDraftModified"
          size="sm"
          variant="outline"
          :disabled="isSaving"
          @click="handleDiscardDraftClick"
        >
          还原草稿
        </Button>
        <Button
          size="sm"
          variant="primary"
          :disabled="!canSubmitSave"
          @click="handleSaveClick"
        >
          {{ isSaving ? '保存中...' : '保存访问控制' }}
        </Button>
      </div>
    </div>

    <!-- 权限判定规则与边界说明 -->
    <SurfaceBox density="compact" class="space-y-2">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <p class="text-xs font-semibold text-foreground">访问控制生效规则与安全边界</p>
        <RouterLink
          to="/keys"
          class="text-xs font-medium text-primary underline-offset-2 hover:underline"
        >
          前往「API 密钥」配置单密钥 IP 名单 →
        </RouterLink>
      </div>
      <ul class="space-y-1 text-xs leading-5 text-muted-foreground list-disc pl-4">
        <li>
          <strong class="text-foreground">黑名单优先：</strong>全局拒绝名单或单密钥拒绝名单中任一层命中来源 IP 即直接拒绝。
        </li>
        <li>
          <strong class="text-foreground">双层白名单分别约束：</strong>全局允许名单与单密钥允许名单各自非空时，来源 IP 必须同时通过两层校验；留空表示该层不额外限制来源。
        </li>
        <li>
          <strong class="text-foreground">可信反向代理：</strong>仅填写受控反向代理或负载均衡的出口 IP/CIDR；列表为空时不采信 <code class="font-mono text-foreground">X-Forwarded-For</code> / <code class="font-mono text-foreground">Forwarded</code> 等转发头，仅使用直连对端地址。保存后立即热更新生效。
        </li>
        <li>
          <strong class="text-foreground">作用域边界：</strong>本策略仅作用于 <code class="font-mono text-foreground">/v1/*</code> 及受保护媒体业务访问，不代替 API Key 鉴权，也不用于限制管理员后台登录。
        </li>
      </ul>
    </SurfaceBox>

    <!-- 加载中 -->
    <PageLoadingState
      v-if="loadState === 'loading'"
      compact
      dashed
      title="正在加载访问控制策略"
      description="读取全局业务 IP/CIDR 黑白名单、可信反向代理及乐观并发版本号。"
    />

    <!-- 加载失败：严禁展示可保存的空策略表单 -->
    <StateBlock
      v-else-if="loadState === 'error'"
      compact
      dashed
      title="访问控制策略加载失败"
      :description="loadError || '无法读取当前访问控制策略，为避免误覆盖线上规则已禁用编辑与保存。'"
    >
      <Button size="sm" variant="outline" root-class="mt-4" @click="loadPolicy(true)">
        重新加载
      </Button>
    </StateBlock>

    <!-- 已就绪：表单编辑区 -->
    <template v-else-if="serverPolicy">
      <!-- 版本元数据摘要 -->
      <div class="security-version-strip">
        <span class="security-version-chip">
          全局名单版本：<strong class="font-mono text-foreground">{{ formatGeneration(serverPolicy.global_generation) }}</strong>
        </span>
        <span class="security-version-chip">
          可信反代版本：<strong class="font-mono text-foreground">{{ formatGeneration(serverPolicy.trusted_proxies_generation) }}</strong>
        </span>
        <span v-if="isDraftModified" class="security-version-chip security-version-chip--dirty">
          有未保存草稿
        </span>
      </div>

      <!-- 缺少合法版本号保护提示 -->
      <div
        v-if="!hasValidGenerations"
        role="alert"
        class="security-callout security-callout--danger"
      >
        <Icon icon="lucide:circle-alert" class="mt-0.5 h-4 w-4 shrink-0" />
        <div class="min-w-0 flex-1 space-y-1">
          <p class="font-semibold">缺少合法策略版本号，已禁用保存</p>
          <p>服务端未返回有效的非负整数版本号，请点击「刷新策略」重新同步后再编辑保存。</p>
        </div>
      </div>

      <!-- 409 并发版本冲突横幅（保留用户当前草稿，绝不自动覆盖） -->
      <div
        v-if="conflictState"
        role="alert"
        class="security-callout security-callout--conflict"
      >
        <Icon icon="lucide:alert-triangle" class="mt-0.5 h-4 w-4 shrink-0" />
        <div class="min-w-0 flex-1 space-y-3">
          <div class="space-y-1">
            <p class="font-semibold">检测到并发版本冲突，已保留您的当前草稿</p>
            <p>{{ conflictState.message }}</p>
          </div>

          <div v-if="conflictState.loadingLatest" class="text-xs text-muted-foreground">
            正在拉取最新服务端策略摘要...
          </div>

          <div v-else-if="conflictState.latestLoadError" class="space-y-2">
            <p class="text-xs text-rose-700 dark:text-rose-300">
              拉取最新服务端状态失败：{{ conflictState.latestLoadError }}
            </p>
            <Button
              size="xs"
              variant="outline"
              :disabled="isSaving"
              @click="refreshConflictLatest"
            >
              重新拉取最新服务端状态
            </Button>
          </div>

          <div v-else-if="conflictState.latestPolicy" class="security-conflict-summary">
            <p class="security-conflict-summary__title">
              最新服务端状态摘要（全局 v{{ formatGeneration(conflictState.latestPolicy.global_generation) }} · 可信反代 v{{ formatGeneration(conflictState.latestPolicy.trusted_proxies_generation) }}）
            </p>
            <div class="grid gap-2 md:grid-cols-3">
              <div class="security-conflict-summary__col">
                <p class="security-conflict-summary__label">
                  全局允许名单（{{ conflictState.latestPolicy.ip_access.allow.length }} 条）
                </p>
                <p class="security-conflict-summary__list font-mono">
                  {{ formatPreviewList(conflictState.latestPolicy.ip_access.allow) }}
                </p>
              </div>
              <div class="security-conflict-summary__col">
                <p class="security-conflict-summary__label">
                  全局拒绝名单（{{ conflictState.latestPolicy.ip_access.deny.length }} 条）
                </p>
                <p class="security-conflict-summary__list font-mono">
                  {{ formatPreviewList(conflictState.latestPolicy.ip_access.deny) }}
                </p>
              </div>
              <div class="security-conflict-summary__col">
                <p class="security-conflict-summary__label">
                  可信反向代理（{{ conflictState.latestPolicy.trusted_proxies.length }} 条）
                </p>
                <p class="security-conflict-summary__list font-mono">
                  {{ formatPreviewList(conflictState.latestPolicy.trusted_proxies) }}
                </p>
              </div>
            </div>
          </div>

          <div class="flex flex-wrap items-center gap-2">
            <Button
              size="xs"
              variant="outline"
              :disabled="isSaving || conflictState.loadingLatest || !conflictState.latestPolicy"
              @click="applyLatestAndDiscardDraft"
            >
              放弃草稿并加载最新配置
            </Button>
            <Button
              size="xs"
              variant="primary"
              :disabled="!canResubmitWithLatest"
              @click="resubmitWithLatestGenerations"
            >
              {{ isSaving ? '提交中...' : '基于最新版本号再次核对提交' }}
            </Button>
          </div>
        </div>
      </div>

      <!-- 400 / 503 / 超时等安全反馈提示 -->
      <div
        v-if="saveError"
        role="alert"
        class="security-callout security-callout--danger"
      >
        <Icon icon="lucide:circle-alert" class="mt-0.5 h-4 w-4 shrink-0" />
        <p class="min-w-0 flex-1 break-words">{{ saveError }}</p>
      </div>

      <div class="grid gap-4 xl:grid-cols-2">
        <!-- 全局业务 IP/CIDR 黑白名单 -->
        <FormSection
          collapsible
          icon="mdi:ip-network-outline"
          title="全局业务 IP / CIDR 黑白名单"
          subtitle="每行一条 IPv4、IPv6 或 CIDR；整框留空代表清空名单。保存后按服务端归一化结果回显。"
        >
          <div class="settings-block-stack">
            <section class="settings-block">
              <IpListTextarea
                id="security-ip-allow"
                v-model="draft.allowText"
                label="全局允许名单（ip_access.allow）"
                field-name="全局允许名单（ip_access.allow）"
                help-text="非空时仅允许命中本名单的来源 IP 访问业务接口；若同时配置单密钥允许名单，需两层同时通过。"
                empty-hint="当前为空列表：全局层不限制来源 IP（仍受拒绝名单与单密钥规则约束）。"
                description="每行一条 IPv4、IPv6 或 CIDR 网段，禁止空行、首尾空格与 %zone 区域标识。"
                :rows="6"
                :disabled="isSaving"
              />
            </section>

            <section class="settings-block">
              <IpListTextarea
                id="security-ip-deny"
                v-model="draft.denyText"
                label="全局拒绝名单（ip_access.deny）"
                field-name="全局拒绝名单（ip_access.deny）"
                help-text="黑名单优先级高于允许名单：命中任意一项即拒绝业务访问。"
                empty-hint="当前为空列表：全局层未配置拒绝规则。"
                description="黑名单优先于任何允许名单生效；整框清空后保存将移除全部全局拒绝条目。"
                :rows="6"
                :disabled="isSaving"
              />
            </section>
          </div>
        </FormSection>

        <!-- 可信反向代理列表 -->
        <FormSection
          collapsible
          icon="mdi:server-network-outline"
          title="可信反向代理（trusted_proxies）"
          subtitle="声明受控反向代理入口 IP 或 CIDR；保存后立即热更新客户端真实 IP 解析器。"
        >
          <div class="settings-block-stack">
            <section class="settings-block">
              <IpListTextarea
                id="security-trusted-proxies"
                v-model="draft.trustedProxiesText"
                label="可信反向代理列表（trusted_proxies）"
                field-name="可信反向代理（trusted_proxies）"
                help-text="仅当直连对端地址命中本列表时，才从右侧可信链解析 X-Forwarded-For / Forwarded；列表为空时不采信任何转发头。"
                empty-hint="当前为空列表：不采信任何转发头，直接以 TCP 对端地址判定业务来源 IP。"
                description="请仅填写您完全控制的 Nginx / Caddy / 云负载均衡等反代出口 IP 或内网 CIDR，切勿填入 0.0.0.0/0 或公网不可信地址段。"
                placeholder="每行填写一个受控反代 IP 或 CIDR，例如：&#10;127.0.0.1&#10;::1&#10;10.0.0.0/8"
                :rows="10"
                :disabled="isSaving"
              />
            </section>
          </div>
        </FormSection>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { RouterLink } from 'vue-router'
import { Icon } from '@iconify/vue'
import { Button } from 'nanocat-ui'
import type { ApiClientError } from '@/api/client'
import { securityApi, type SecurityIpPolicy } from '@/api/security'
import FormSection from '@/components/ai/FormSection.vue'
import IpListTextarea from '@/components/ai/IpListTextarea.vue'
import PageLoadingState from '@/components/ai/PageLoadingState.vue'
import StateBlock from '@/components/ai/StateBlock.vue'
import SurfaceBox from '@/components/ai/SurfaceBox.vue'
import { useConfirmDialog } from '@/composables/useConfirmDialog'
import { createLatestRequestGuard, isRequestCanceledError } from '@/composables/useListRouteState'
import { useToast } from '@/composables/useToast'
import {
  formatIpListToText,
  isValidGeneration,
  normalizeIpTextareaForCompare,
  parseAndValidateIpListText,
} from '@/lib/ipPolicyValidation'

interface ConflictState {
  message: string
  loadingLatest: boolean
  latestPolicy: SecurityIpPolicy | null
  latestLoadError: string
}

const toast = useToast()
const confirmDialog = useConfirmDialog()
const readGuard = createLatestRequestGuard()
// 生命周期代次：卸载或强制清理时递增，阻断在途写响应晚到后弹 toast 或发起孤儿拉取
let lifecycleEpoch = 0

const loadState = ref<'loading' | 'ready' | 'error'>('loading')
const loadError = ref('')
const serverPolicy = ref<SecurityIpPolicy | null>(null)
const isSaving = ref(false)
const saveError = ref('')
const conflictState = ref<ConflictState | null>(null)

const draft = reactive({
  allowText: '',
  denyText: '',
  trustedProxiesText: '',
})

const allowValidation = computed(() =>
  parseAndValidateIpListText(draft.allowText, '全局允许名单（ip_access.allow）'),
)
const denyValidation = computed(() =>
  parseAndValidateIpListText(draft.denyText, '全局拒绝名单（ip_access.deny）'),
)
const trustedProxiesValidation = computed(() =>
  parseAndValidateIpListText(draft.trustedProxiesText, '可信反向代理（trusted_proxies）'),
)

const hasValidationErrors = computed(() => (
  !allowValidation.value.valid
  || !denyValidation.value.valid
  || !trustedProxiesValidation.value.valid
))

const hasValidGenerations = computed(() => (
  serverPolicy.value !== null
  && isValidGeneration(serverPolicy.value.global_generation)
  && isValidGeneration(serverPolicy.value.trusted_proxies_generation)
))

const isDraftModified = computed(() => {
  if (loadState.value !== 'ready' || !serverPolicy.value) return false
  return (
    normalizeIpTextareaForCompare(draft.allowText) !== formatIpListToText(serverPolicy.value.ip_access.allow)
    || normalizeIpTextareaForCompare(draft.denyText) !== formatIpListToText(serverPolicy.value.ip_access.deny)
    || normalizeIpTextareaForCompare(draft.trustedProxiesText) !== formatIpListToText(serverPolicy.value.trusted_proxies)
  )
})

const hasUnsavedChanges = computed(() => (
  isDraftModified.value || Boolean(conflictState.value) || isSaving.value
))

const canSubmitSave = computed(() => (
  loadState.value === 'ready'
  && hasValidGenerations.value
  && !hasValidationErrors.value
  && !isSaving.value
  && !conflictState.value
))

const canResubmitWithLatest = computed(() => {
  const latest = conflictState.value?.latestPolicy
  return Boolean(
    latest
    && !conflictState.value?.loadingLatest
    && isValidGeneration(latest.global_generation)
    && isValidGeneration(latest.trusted_proxies_generation)
    && !hasValidationErrors.value
    && !isSaving.value,
  )
})

function formatGeneration(value: number | null | undefined): string {
  return isValidGeneration(value) ? String(value) : '未知'
}

function formatPreviewList(items: readonly string[]): string {
  if (!items.length) return '（空列表）'
  if (items.length <= 5) return items.join('\n')
  return `${items.slice(0, 5).join('\n')}\n… 另有 ${items.length - 5} 条`
}

function syncDraftFromPolicy(policy: SecurityIpPolicy) {
  draft.allowText = formatIpListToText(policy.ip_access.allow)
  draft.denyText = formatIpListToText(policy.ip_access.deny)
  draft.trustedProxiesText = formatIpListToText(policy.trusted_proxies)
}

function formatSafePolicyError(error: unknown, fallback: string): string {
  const err = error as (ApiClientError & { code?: string }) | null
  if (!err) return fallback
  if (err.code === 'ECONNABORTED' || /timeout/i.test(String(err.message || ''))) {
    return '请求超时，未能确认保存结果且未自动重试；请先刷新确认最新策略状态。'
  }
  if (err.status === 503) {
    return err.message || '访问控制策略存储暂不可用，本次未保存任何更改，请稍后重试。'
  }
  if (err.status === 400) {
    return err.message || '输入包含非法 IP/CIDR 规则，请核对行号提示后修正。'
  }
  return err.message || fallback
}

async function loadPolicy(resetDraft = true) {
  const req = readGuard.begin()
  loadState.value = 'loading'
  loadError.value = ''
  saveError.value = ''
  conflictState.value = null

  try {
    const policy = await securityApi.getIpPolicy({ signal: req.signal })
    if (!req.isCurrent()) return
    serverPolicy.value = policy
    if (resetDraft) {
      syncDraftFromPolicy(policy)
    }
    loadState.value = 'ready'
  } catch (error: unknown) {
    if (isRequestCanceledError(error) || !req.isCurrent()) return
    serverPolicy.value = null
    loadState.value = 'error'
    loadError.value = formatSafePolicyError(error, '加载访问控制策略失败，请稍后重试。')
  }
}

async function refreshConflictLatest() {
  if (!conflictState.value) return
  const req = readGuard.begin()
  conflictState.value = {
    ...conflictState.value,
    loadingLatest: true,
    latestLoadError: '',
  }
  try {
    const latest = await securityApi.getIpPolicy({ signal: req.signal })
    if (!req.isCurrent() || !conflictState.value) return
    conflictState.value = {
      ...conflictState.value,
      loadingLatest: false,
      latestPolicy: latest,
      latestLoadError: '',
    }
  } catch (error: unknown) {
    if (isRequestCanceledError(error) || !req.isCurrent() || !conflictState.value) return
    conflictState.value = {
      ...conflictState.value,
      loadingLatest: false,
      latestPolicy: null,
      latestLoadError: formatSafePolicyError(error, '拉取最新服务端状态失败'),
    }
  }
}

async function handleReloadClick() {
  if (isSaving.value) return
  if (isDraftModified.value || conflictState.value) {
    const confirmed = await confirmDialog.ask({
      title: '放弃未保存的访问控制草稿？',
      message: '刷新策略将丢弃当前未保存的修改并重新加载服务端最新配置，是否继续？',
      confirmText: '丢弃并刷新',
      cancelText: '取消',
    })
    if (!confirmed) return
  }
  await loadPolicy(true)
}

async function handleDiscardDraftClick() {
  if (isSaving.value || !serverPolicy.value) return
  const confirmed = await confirmDialog.ask({
    title: '还原访问控制草稿',
    message: '确定还原为上次加载/保存的策略内容吗？当前未保存修改将被丢弃。',
    confirmText: '确认还原',
    cancelText: '取消',
  })
  if (!confirmed) return
  discardDraft()
}

function applyLatestAndDiscardDraft() {
  const latest = conflictState.value?.latestPolicy
  if (!latest || isSaving.value) return
  serverPolicy.value = latest
  syncDraftFromPolicy(latest)
  conflictState.value = null
  saveError.value = ''
  toast.info('已放弃草稿并加载最新访问控制配置')
}

async function submitWithGenerations(expectedGlobalGen: number, expectedProxyGen: number) {
  if (isSaving.value) return
  if (hasValidationErrors.value) {
    const firstError =
      allowValidation.value.errors[0]
      || denyValidation.value.errors[0]
      || trustedProxiesValidation.value.errors[0]
    if (firstError) {
      saveError.value = firstError.message
      toast.error(firstError.message)
    }
    return
  }

  const myLifecycle = lifecycleEpoch
  isSaving.value = true
  saveError.value = ''

  try {
    const saved = await securityApi.saveIpPolicy({
      ip_access: {
        allow: allowValidation.value.entries,
        deny: denyValidation.value.entries,
      },
      trusted_proxies: trustedProxiesValidation.value.entries,
      expected_global_generation: expectedGlobalGen,
      expected_trusted_proxies_generation: expectedProxyGen,
    })
    if (myLifecycle !== lifecycleEpoch) return
    serverPolicy.value = {
      ip_access: saved.ip_access,
      trusted_proxies: saved.trusted_proxies,
      global_generation: saved.global_generation,
      trusted_proxies_generation: saved.trusted_proxies_generation,
    }
    syncDraftFromPolicy(serverPolicy.value)
    conflictState.value = null
    saveError.value = ''
    toast.success('访问控制策略已保存并生效')
  } catch (error: unknown) {
    if (myLifecycle !== lifecycleEpoch) return
    const err = error as ApiClientError | null
    if (err?.status === 409 || err?.code === 'generation_conflict') {
      // 409 并发冲突：严禁覆写用户当前草稿，单独拉取最新服务端状态供核对
      conflictState.value = {
        message: '在您编辑期间已有其他会话更新了访问控制策略，本次未提交覆盖。请核对下方最新服务端摘要后选择放弃草稿或基于最新版本号重新提交。',
        loadingLatest: true,
        latestPolicy: null,
        latestLoadError: '',
      }
      toast.warning('访问控制策略发生并发版本冲突，已保留当前草稿')
      void refreshConflictLatest()
      return
    }
    const msg = formatSafePolicyError(error, '保存访问控制策略失败，请稍后重试。')
    saveError.value = msg
    toast.error(msg)
  } finally {
    if (myLifecycle !== lifecycleEpoch) return
    isSaving.value = false
  }
}

async function handleSaveClick() {
  if (!canSubmitSave.value || !serverPolicy.value) return
  const globalGen = serverPolicy.value.global_generation
  const proxyGen = serverPolicy.value.trusted_proxies_generation
  if (!isValidGeneration(globalGen) || !isValidGeneration(proxyGen)) return
  await submitWithGenerations(globalGen, proxyGen)
}

async function resubmitWithLatestGenerations() {
  const latest = conflictState.value?.latestPolicy
  if (!latest || !canResubmitWithLatest.value) return
  const globalGen = latest.global_generation
  const proxyGen = latest.trusted_proxies_generation
  if (!isValidGeneration(globalGen) || !isValidGeneration(proxyGen)) return
  await submitWithGenerations(globalGen, proxyGen)
}

function discardDraft() {
  conflictState.value = null
  saveError.value = ''
  if (serverPolicy.value) {
    syncDraftFromPolicy(serverPolicy.value)
  } else {
    draft.allowText = ''
    draft.denyText = ''
    draft.trustedProxiesText = ''
  }
}

function forceCleanup() {
  lifecycleEpoch += 1
  isSaving.value = false
  readGuard.cancel()
  conflictState.value = null
  saveError.value = ''
  loadError.value = ''
  serverPolicy.value = null
  draft.allowText = ''
  draft.denyText = ''
  draft.trustedProxiesText = ''
}

defineExpose({
  hasUnsavedChanges,
  discardDraft,
  forceCleanup,
})

onMounted(() => {
  void loadPolicy(true)
})

onBeforeUnmount(() => {
  lifecycleEpoch += 1
  readGuard.cancel()
})
</script>

<style scoped>
.security-version-strip {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.5rem;
}

.security-version-chip {
  display: inline-flex;
  align-items: center;
  gap: 0.25rem;
  padding: 0.2rem 0.55rem;
  border-radius: var(--radius, 2px);
  border: 1px solid hsl(var(--border));
  background: hsl(var(--muted) / 0.35);
  font-size: 11px;
  color: hsl(var(--muted-foreground));
  font-variant-numeric: tabular-nums;
}

.security-version-chip--dirty {
  border-color: color-mix(in srgb, #d97706 48%, transparent);
  background: color-mix(in srgb, #d97706 12%, transparent);
  color: #b45309;
  font-weight: 600;
}

.security-callout {
  display: flex;
  align-items: flex-start;
  gap: 0.65rem;
  padding: 0.75rem 0.9rem;
  border-radius: var(--radius, 2px);
  font-size: 12px;
  line-height: 1.5;
}

.security-callout--danger {
  border: 1px solid color-mix(in srgb, #dc2626 48%, transparent);
  background: color-mix(in srgb, #dc2626 9%, transparent);
  color: #991b1b;
}

.security-callout--conflict {
  border: 1.5px solid color-mix(in srgb, #d97706 60%, transparent);
  background: color-mix(in srgb, #f59e0b 11%, transparent);
  color: hsl(var(--foreground));
}

.security-conflict-summary {
  padding: 0.65rem 0.75rem;
  border-radius: var(--radius, 2px);
  border: 1px solid hsl(var(--border));
  background: hsl(var(--card));
  display: flex;
  flex-direction: column;
  gap: 0.5rem;
}

.security-conflict-summary__title {
  font-size: 11px;
  font-weight: 600;
  color: hsl(var(--foreground));
}

.security-conflict-summary__col {
  padding: 0.45rem 0.55rem;
  border-radius: var(--radius, 2px);
  background: hsl(var(--muted) / 0.35);
  display: flex;
  flex-direction: column;
  gap: 0.25rem;
}

.security-conflict-summary__label {
  font-size: 11px;
  font-weight: 600;
  color: hsl(var(--muted-foreground));
}

.security-conflict-summary__list {
  font-size: 11px;
  line-height: 1.45;
  white-space: pre-wrap;
  word-break: break-all;
  color: hsl(var(--foreground));
}

html[data-theme='dark'] .security-version-chip--dirty {
  color: #fcd34d;
}

html[data-theme='dark'] .security-callout--danger {
  border-color: color-mix(in srgb, #f87171 50%, transparent);
  background: color-mix(in srgb, #dc2626 16%, transparent);
  color: #fca5a5;
}

html[data-theme='dark'] .security-callout--conflict {
  border-color: color-mix(in srgb, #fbbf24 55%, transparent);
  background: color-mix(in srgb, #d97706 16%, transparent);
}
</style>

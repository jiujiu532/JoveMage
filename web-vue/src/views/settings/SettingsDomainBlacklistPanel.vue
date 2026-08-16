<template>
  <div class="space-y-4">
    <!-- 渠道 tab：公用规则全渠道生效；渠道独立规则仅当前渠道 -->
    <div class="flex flex-wrap items-center gap-2">
      <span class="text-xs font-medium text-muted-foreground">渠道:</span>
      <div class="flex flex-wrap gap-1.5">
        <button
          v-for="tab in CHANNEL_TABS"
          :key="tab.value"
          type="button"
          class="rounded-sm border px-3 py-1.5 text-xs font-medium transition-colors"
          :class="activeChannel === tab.value
            ? 'border-foreground bg-foreground text-background'
            : 'border-border bg-card text-foreground hover:bg-muted/40'"
          @click="switchChannel(tab.value)"
        >
          {{ tab.label }}
        </button>
      </div>
      <span class="text-[11px] text-muted-foreground">
        {{ activeChannel === 'global' ? '公用规则/域名对所有渠道生效' : '此处仅管理当前渠道 + 公用；公用条目带「公用」徽标' }}
      </span>
    </div>

    <FormSection collapsible icon="mdi:shield-lock-outline" title="自动拉黑规则" subtitle="内置规则仅 ChatGPT 生效；自定义规则随右上角保存设置写入。">
      <SurfaceBox density="compact">
        <p class="text-xs leading-5 text-muted-foreground">
          内置规则只读、仅注册 ChatGPT 账号时触发；自定义规则随右上角「保存设置」写入。黑名单条目本身点操作即调 API 生效。
        </p>
      </SurfaceBox>

      <div class="space-y-2">
        <div class="flex flex-wrap items-center gap-2">
          <p class="text-xs font-medium text-foreground">内置规则</p>
          <span v-if="activeChannel !== 'chatgpt'" class="text-[11px] text-muted-foreground">
            （仅 ChatGPT 渠道有内置规则；当前 {{ channelLabel(activeChannel) }} 渠道只按下方自定义规则判断）
          </span>
        </div>
        <div v-if="visibleBuiltinRules.length" class="space-y-2">
          <div
            v-for="(rule, index) in visibleBuiltinRules"
            :key="rule.id || `builtin_${index}`"
            class="settings-list-row"
          >
            <div class="min-w-0 space-y-0.5">
              <p class="font-medium text-foreground">{{ rule.label || rule.description || rule.id || '内置规则' }}</p>
              <p class="font-mono text-muted-foreground">{{ rule.match }}</p>
              <p v-if="rule.description && rule.label" class="text-muted-foreground">{{ rule.description }}</p>
            </div>
            <MetaChip size="xs" tone="muted" variant="outline">ChatGPT 始终生效</MetaChip>
          </div>
        </div>
      </div>

      <div class="space-y-2">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <p class="text-xs font-medium text-foreground">自定义规则</p>
          <Button size="xs" variant="outline" @click="addCustomRule">添加规则</Button>
        </div>
        <div v-if="localRules.length" class="space-y-2">
          <div
            v-for="(rule, index) in localRules"
            :key="rule.id || `custom_${index}`"
            class="settings-list-row settings-list-row--rule"
          >
            <div class="min-w-0 space-y-1">
              <div class="flex flex-wrap items-center gap-1.5">
                <MetaChip v-if="isSharedCustomRule(rule)" size="xs" tone="muted" variant="outline">公用</MetaChip>
                <span v-if="isSharedCustomRule(rule)" class="text-[11px] text-muted-foreground">请在「公用」tab 编辑</span>
              </div>
              <Input
                :model-value="rule.match"
                block
                root-class="font-mono"
                :disabled="isSharedCustomRule(rule)"
                placeholder="错误文案子串，至少 8 字符，例如 cannot create your account"
                @update:model-value="updateCustomRule(index, { match: String($event || '') })"
              />
              <p
                v-if="rule.match.trim().length > 0 && rule.match.trim().length < 8"
                class="text-[11px] text-amber-600 dark:text-amber-400"
              >
                匹配串不足 8 字符，保存设置时会被后端丢弃
              </p>
            </div>
            <Checkbox
              :model-value="rule.enabled !== false"
              :disabled="isSharedCustomRule(rule)"
              @update:model-value="updateCustomRule(index, { enabled: Boolean($event) })"
            >
              启用
            </Checkbox>
            <Button
              size="xs"
              variant="outline"
              :disabled="isSharedCustomRule(rule)"
              @click="removeCustomRule(index)"
            >
              删除
            </Button>
          </div>
        </div>
        <StateBlock v-else compact dashed>
          暂无自定义规则。修改后请点右上角「保存设置」。
        </StateBlock>
      </div>
    </FormSection>

    <FormSection collapsible icon="mdi:format-list-bulleted" title="黑名单列表" subtitle="按域名管理拉黑条目，操作即时生效。">
      <div class="flex flex-col gap-2 sm:flex-row sm:flex-wrap sm:items-center sm:justify-between">
        <Input
          v-model.trim="searchQuery"
          block
          root-class="sm:max-w-xs"
          placeholder="搜索域名 / 原因 / 邮箱"
        />
        <div class="flex flex-wrap gap-2">
          <Button size="sm" variant="outline" :disabled="loading || busy !== ''" @click="loadList">
            {{ loading ? '刷新中...' : '刷新列表' }}
          </Button>
          <Button size="sm" variant="outline" :disabled="busy !== ''" @click="exportAll">
            {{ busy === 'export-all' ? '导出中...' : '导出全部' }}
          </Button>
          <Button size="sm" variant="outline" :disabled="busy !== ''" @click="triggerImport()">
            导入全部
          </Button>
          <input
            ref="importInputRef"
            type="file"
            accept="application/json,.json"
            class="hidden"
            @change="onImportFileChange"
          >
        </div>
      </div>

      <PageLoadingState
        v-if="loading && !entries.length"
        compact
        title="正在读取域名黑名单"
        description="按约定路径请求 /api/register/domain-blacklist。"
      />

      <StateBlock v-else-if="loadError" compact dashed>
        {{ loadError }}
      </StateBlock>

      <div v-else class="space-y-3">
        <article
          v-for="group in displayGroups"
          :key="group.key"
          class="overflow-hidden rounded-sm border border-border bg-card"
        >
          <button
            type="button"
            class="flex w-full items-center justify-between gap-3 px-3 py-2.5 text-left hover:bg-muted/30"
            @click="toggleGroup(group.key)"
          >
            <div class="min-w-0">
              <p class="text-sm font-medium text-foreground">{{ group.title }}</p>
              <p class="mt-0.5 text-[11px] text-muted-foreground">
                {{ group.legacy ? '遗留 / 已删除服务' : group.providerRef }}
              </p>
            </div>
            <div class="flex shrink-0 items-center gap-2">
              <MetaChip size="xs" tone="muted">{{ group.entries.length }} 条</MetaChip>
              <CollapseCaret :open="!collapsed[group.key]" />
            </div>
          </button>

          <div v-if="!collapsed[group.key]" class="space-y-3 border-t border-border px-3 py-3">
            <div v-if="!group.legacy" class="flex flex-col gap-2 lg:flex-row lg:items-end">
              <FormField label="添加域名" class="min-w-0 flex-1">
                <Input
                  v-model.trim="addDomainDraft[group.providerRef]"
                  block
                  root-class="font-mono"
                  placeholder="example.com"
                />
              </FormField>
              <FormField label="原因（可选）" class="min-w-0 flex-1">
                <Input
                  v-model.trim="addReasonDraft[group.providerRef]"
                  block
                  placeholder="可选"
                />
              </FormField>
              <div class="flex flex-wrap gap-2 pb-0.5">
                <Button
                  size="sm"
                  variant="primary"
                  :disabled="busy === `add:${group.providerRef}`"
                  @click="addDomain(group.providerRef)"
                >
                  {{ busy === `add:${group.providerRef}` ? '添加中...' : '添加' }}
                </Button>
                <Button
                  size="sm"
                  variant="outline"
                  :disabled="busy !== ''"
                  @click="exportGroup(group.providerRef)"
                >
                  导出本组
                </Button>
                <Button
                  size="sm"
                  variant="outline"
                  :disabled="busy !== ''"
                  @click="triggerImport(group.providerRef)"
                >
                  导入本组
                </Button>
              </div>
            </div>

            <div v-if="group.entries.length" class="overflow-x-auto">
              <table class="min-w-full border-collapse text-left text-xs">
                <thead>
                  <tr class="border-b border-border text-muted-foreground">
                    <th class="px-2 py-1.5 font-medium">域名</th>
                    <th class="px-2 py-1.5 font-medium">渠道</th>
                    <th class="px-2 py-1.5 font-medium">来源</th>
                    <th class="px-2 py-1.5 font-medium">原因</th>
                    <th class="px-2 py-1.5 font-medium">命中</th>
                    <th class="px-2 py-1.5 font-medium">最近拉黑</th>
                    <th class="px-2 py-1.5 font-medium">样例邮箱</th>
                    <th class="px-2 py-1.5 font-medium"></th>
                  </tr>
                </thead>
                <tbody>
                  <tr
                    v-for="entry in group.entries"
                    :key="entryRowKey(entry)"
                    class="border-b border-border/70 last:border-b-0"
                  >
                    <td class="px-2 py-2 font-mono text-foreground">{{ entry.domain }}</td>
                    <td class="px-2 py-2">
                      <MetaChip
                        size="xs"
                        :tone="entryChannelOf(entry) === 'global' ? 'muted' : 'default'"
                        variant="outline"
                      >
                        {{ channelLabel(entryChannelOf(entry)) }}
                      </MetaChip>
                    </td>
                    <td class="px-2 py-2 text-muted-foreground">{{ entry.source || '—' }}</td>
                    <td class="max-w-[12rem] truncate px-2 py-2 text-muted-foreground" :title="entry.reason || ''">
                      {{ entry.reason || '—' }}
                    </td>
                    <td class="px-2 py-2 tabular-nums text-muted-foreground">{{ entry.hit_count ?? 0 }}</td>
                    <td class="px-2 py-2 text-muted-foreground">{{ formatBannedAt(entry.last_banned_at) }}</td>
                    <td class="max-w-[12rem] truncate px-2 py-2 font-mono text-muted-foreground" :title="entry.sample_email || ''">
                      {{ entry.sample_email || '—' }}
                    </td>
                    <td class="px-2 py-2 text-right">
                      <Button
                        size="xs"
                        variant="outline"
                        :disabled="busy === `remove:${entryRowKey(entry)}`"
                        @click="removeEntry(entry)"
                      >
                        解除
                      </Button>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
            <StateBlock v-else compact dashed>
              本组暂无匹配条目。
            </StateBlock>
          </div>
        </article>

        <StateBlock v-if="!displayGroups.length" compact dashed>
          暂无黑名单分组。请确认邮箱 Provider 已配置，或导入名单。
        </StateBlock>
      </div>
    </FormSection>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { Button, Checkbox, FormField, Input } from 'nanocat-ui'
import CollapseCaret from '@/components/ai/CollapseCaret.vue'
import FormSection from '@/components/ai/FormSection.vue'
import {
  domainBlacklistProviderRef,
  registerApi,
  type DomainBlacklistBuiltinRule,
  type DomainBlacklistEntry,
  type DomainBlacklistImportMode,
  type DomainBlacklistProvider,
} from '@/api/register'
import MetaChip from '@/components/ai/MetaChip.vue'
import PageLoadingState from '@/components/ai/PageLoadingState.vue'
import StateBlock from '@/components/ai/StateBlock.vue'
import SurfaceBox from '@/components/ai/SurfaceBox.vue'
import { useChannels } from '@/composables/useChannels'
import { channelShortName, getChannel } from '@/config/channels'
import { useConfirmDialog } from '@/composables/useConfirmDialog'
import { useToast } from '@/composables/useToast'
import { saveBlob } from '@/lib/downloads'
import type { DomainBanRule, DomainBanRulesByChannel } from '@/types/api'

const props = defineProps<{
  rules: DomainBanRulesByChannel
}>()

const emit = defineEmits<{
  'update:rules': [value: DomainBanRulesByChannel]
}>()

const toast = useToast()
const confirmDialog = useConfirmDialog()

const loading = ref(false)
const loadError = ref('')
const busy = ref('')
const searchQuery = ref('')
const entries = ref<DomainBlacklistEntry[]>([])
const providers = ref<DomainBlacklistProvider[]>([])
const builtinRules = ref<DomainBlacklistBuiltinRule[]>([])
const collapsed = reactive<Record<string, boolean>>({})
const addDomainDraft = reactive<Record<string, string>>({})
const addReasonDraft = reactive<Record<string, string>>({})
const importInputRef = ref<HTMLInputElement | null>(null)
const pendingImportProviderRef = ref<string | undefined>(undefined)
/** 并发 load 序号：只应用最后一次响应，避免 loading 短路跳过刷新 */
let loadSeq = 0
let pendingReload = false

const LEGACY_GROUP_KEY = '__legacy__'

// 渠道 tab：公用(global) + 全部可注册渠道（registerable=true）。
// 黑名单只在注册业务上有意义，故只列可注册渠道；新增注册渠道自动出现。
const { loadChannels, registerableChannels } = useChannels()

const CHANNEL_TABS = computed(() => [
  { value: 'global', label: '公用' },
  ...registerableChannels.value.map((channel) => ({
    value: channel.id,
    label: channelShortName(channel) || channel.name,
  })),
])
const activeChannel = ref<string>('global')

function globalRuleIdSet(): Set<string> {
  const buckets = props.rules && typeof props.rules === 'object' ? props.rules : {}
  const shared = Array.isArray(buckets.global) ? buckets.global : []
  return new Set(shared.map((r) => String(r.id || '')).filter(Boolean))
}

/** 渠道 tab 里展示的公用规则只读，避免从渠道页误改/误删公用桶 */
function isSharedCustomRule(rule: DomainBanRule): boolean {
  if (activeChannel.value === 'global') return false
  const id = String(rule.id || '').trim()
  return Boolean(id && globalRuleIdSet().has(id))
}

// ChatGPT 内置风控短语仅 chatgpt 渠道生效；其它 tab 不展示以免误导
const visibleBuiltinRules = computed(() => {
  if (activeChannel.value !== 'chatgpt') return []
  return builtinRules.value
})

// 当前渠道生效的自定义规则（本渠道桶 + 公用桶）；公用 tab 只显公用桶
const localRules = computed<DomainBanRule[]>({
  get: () => {
    const buckets = props.rules && typeof props.rules === 'object' ? props.rules : {}
    if (activeChannel.value === 'global') {
      return Array.isArray(buckets.global) ? buckets.global : []
    }
    const own = Array.isArray(buckets[activeChannel.value]) ? buckets[activeChannel.value]! : []
    const shared = Array.isArray(buckets.global) ? buckets.global : []
    return [...shared, ...own]
  },
  set: (list: DomainBanRule[]) => {
    const buckets: DomainBanRulesByChannel = { ...(props.rules || {}) }
    if (activeChannel.value === 'global') {
      buckets.global = list
    } else {
      // 渠道 tab：公用规则只读展示，写回时强制保留原公用桶；列表中非公用 id 进本渠道桶
      const prevShared = Array.isArray(buckets.global) ? buckets.global : []
      const sharedIds = new Set(prevShared.map((r) => String(r.id || '')).filter(Boolean))
      const nextOwn: DomainBanRule[] = []
      for (const rule of list) {
        const id = String(rule.id || '').trim()
        if (id && sharedIds.has(id)) continue
        nextOwn.push(rule)
      }
      buckets.global = prevShared
      buckets[activeChannel.value] = nextOwn
    }
    emit('update:rules', buckets)
  },
})

type DisplayGroup = {
  key: string
  providerRef: string
  title: string
  legacy: boolean
  entries: DomainBlacklistEntry[]
}

function normalizeEntry(raw: unknown): DomainBlacklistEntry | null {
  if (!raw || typeof raw !== 'object') return null
  const source = raw as Record<string, unknown>
  const provider_ref = String(source.provider_ref || '').trim()
  const domain = String(source.domain || '').trim()
  if (!provider_ref || !domain) return null
  return {
    ...source,
    provider_ref,
    domain,
    channel_id: source.channel_id != null ? String(source.channel_id) : undefined,
    source: source.source != null ? String(source.source) : undefined,
    reason: source.reason != null ? String(source.reason) : undefined,
    hit_count: Number.isFinite(Number(source.hit_count)) ? Number(source.hit_count) : 0,
    last_banned_at: source.last_banned_at != null ? String(source.last_banned_at) : undefined,
    sample_email: source.sample_email != null ? String(source.sample_email) : undefined,
  }
}

function applyListResponse(data: {
  entries?: unknown
  providers?: unknown
  builtin_rules?: unknown
}) {
  const nextEntries = Array.isArray(data.entries)
    ? data.entries.map(normalizeEntry).filter((item): item is DomainBlacklistEntry => Boolean(item))
    : []
  const nextProviders = Array.isArray(data.providers)
    ? data.providers.filter((item): item is DomainBlacklistProvider => Boolean(item && typeof item === 'object'))
    : []
  const nextBuiltin = Array.isArray(data.builtin_rules)
    ? data.builtin_rules
      .filter((item): item is DomainBlacklistBuiltinRule => Boolean(item && typeof item === 'object'))
      .map((item) => {
        const match = String(item.match || '').trim()
        const label = item.label != null ? String(item.label).trim() : ''
        const description = item.description != null ? String(item.description).trim() : ''
        return {
          ...item,
          match,
          label: label || undefined,
          description: description || undefined,
        }
      })
      .filter((item) => item.match || item.label || item.id)
    : []

  entries.value = nextEntries
  providers.value = nextProviders
  builtinRules.value = nextBuiltin
}

function entryChannelOf(entry: DomainBlacklistEntry): string {
  return String(entry.channel_id || activeChannel.value || 'chatgpt').trim().toLowerCase() || 'chatgpt'
}

function entryRowKey(entry: DomainBlacklistEntry): string {
  return `${entryChannelOf(entry)}:${entry.provider_ref}:${entry.domain}`
}

function channelLabel(channelId: string): string {
  const cid = String(channelId || '').trim().toLowerCase()
  if (cid === 'global') return '公用'
  const descriptor = getChannel(cid)
  if (descriptor) return channelShortName(descriptor) || descriptor.name
  return cid || '—'
}

function entryMatchesSearch(entry: DomainBlacklistEntry, query: string) {
  if (!query) return true
  const hay = [
    entry.domain,
    entry.source,
    entry.reason,
    entry.sample_email,
    entry.provider_ref,
    entry.channel_id,
    channelLabel(entryChannelOf(entry)),
  ]
    .map((part) => String(part || '').toLowerCase())
    .join(' ')
  return hay.includes(query)
}

const displayGroups = computed<DisplayGroup[]>(() => {
  const query = searchQuery.value.trim().toLowerCase()
  const visibleProviders = providers.value.filter((provider) => provider.excluded !== true)
  const providerRefSet = new Set(
    visibleProviders
      .map((provider) => domainBlacklistProviderRef(provider))
      .filter(Boolean),
  )

  const filtered = entries.value.filter((entry) => entryMatchesSearch(entry, query))
  const groups: DisplayGroup[] = []

  for (const provider of visibleProviders) {
    const providerRef = domainBlacklistProviderRef(provider)
    if (!providerRef) continue
    const title = String(provider.label || provider.name || provider.type || providerRef).trim() || providerRef
    const groupEntries = filtered
      .filter((entry) => entry.provider_ref === providerRef)
      .slice()
      .sort((a, b) => a.domain.localeCompare(b.domain))
    groups.push({
      key: providerRef,
      providerRef,
      title,
      legacy: false,
      entries: groupEntries,
    })
    if (collapsed[providerRef] === undefined) collapsed[providerRef] = false
  }

  const legacyEntries = filtered
    .filter((entry) => !providerRefSet.has(entry.provider_ref))
    .slice()
    .sort((a, b) => {
      const byProvider = a.provider_ref.localeCompare(b.provider_ref)
      return byProvider || a.domain.localeCompare(b.domain)
    })

  if (legacyEntries.length) {
    groups.push({
      key: LEGACY_GROUP_KEY,
      providerRef: LEGACY_GROUP_KEY,
      title: '遗留 / 已删除服务',
      legacy: true,
      entries: legacyEntries,
    })
    if (collapsed[LEGACY_GROUP_KEY] === undefined) collapsed[LEGACY_GROUP_KEY] = false
  }

  return groups
})

function formatBannedAt(value?: string) {
  const raw = String(value || '').trim()
  if (!raw) return '—'
  const date = new Date(raw)
  if (Number.isNaN(date.getTime())) return raw
  return date.toLocaleString()
}

function toggleGroup(key: string) {
  collapsed[key] = !collapsed[key]
}

function cloneRules(rules: DomainBanRule[]): DomainBanRule[] {
  return rules.map((rule, index) => ({
    id: rule.id || `rule_${index + 1}`,
    match: String(rule.match || ''),
    enabled: rule.enabled !== false,
  }))
}

function addCustomRule() {
  const next = cloneRules(localRules.value)
  next.push({
    id: `rule_${Date.now()}`,
    match: '',
    enabled: true,
  })
  localRules.value = next
}

function updateCustomRule(index: number, patch: Partial<DomainBanRule>) {
  const current = localRules.value[index]
  if (!current || isSharedCustomRule(current)) return
  const next = cloneRules(localRules.value)
  if (!next[index]) return
  next[index] = {
    ...next[index],
    ...patch,
    match: patch.match != null ? String(patch.match) : next[index].match,
  }
  localRules.value = next
}

function removeCustomRule(index: number) {
  const current = localRules.value[index]
  if (!current || isSharedCustomRule(current)) return
  const next = cloneRules(localRules.value)
  next.splice(index, 1)
  localRules.value = next
}

async function loadList() {
  if (loading.value) {
    pendingReload = true
    return
  }
  loading.value = true
  loadError.value = ''
  const seq = ++loadSeq
  try {
    const data = await registerApi.getDomainBlacklist(activeChannel.value)
    if (seq !== loadSeq) return
    applyListResponse(data || {})
  } catch (error: any) {
    if (seq !== loadSeq) return
    loadError.value = error?.message || '域名黑名单加载失败'
    toast.error(loadError.value)
  } finally {
    if (seq === loadSeq) {
      loading.value = false
    }
    if (pendingReload) {
      pendingReload = false
      void loadList()
    }
  }
}

async function refreshAfterMutation() {
  await loadList()
}

async function addDomain(providerRef: string) {
  const domain = String(addDomainDraft[providerRef] || '').trim()
  if (!domain) {
    toast.warning('请填写域名')
    return
  }
  const reason = String(addReasonDraft[providerRef] || '').trim()
  busy.value = `add:${providerRef}`
  try {
    await registerApi.addDomainBlacklist({
      provider_ref: providerRef,
      domain,
      channel_id: activeChannel.value,
      ...(reason ? { reason } : {}),
    })
    addDomainDraft[providerRef] = ''
    addReasonDraft[providerRef] = ''
    toast.success('域名已加入黑名单')
    await refreshAfterMutation()
  } catch (error: any) {
    toast.error(error?.message || '添加失败')
  } finally {
    busy.value = ''
  }
}

async function removeEntry(entry: DomainBlacklistEntry) {
  const confirmed = await confirmDialog.ask({
    title: '解除黑名单',
    message: `确认将 ${entry.domain} 从「${entry.provider_ref}」黑名单中解除？`,
    confirmText: '解除',
    cancelText: '取消',
  })
  if (!confirmed) return

  busy.value = `remove:${entryRowKey(entry)}`
  try {
    await registerApi.removeDomainBlacklist({
      provider_ref: entry.provider_ref,
      domain: entry.domain,
      channel_id: entryChannelOf(entry),
    })
    toast.success('已解除')
    await refreshAfterMutation()
  } catch (error: any) {
    toast.error(error?.message || '解除失败')
  } finally {
    busy.value = ''
  }
}

function downloadJson(payload: unknown, filename: string) {
  const text = `${JSON.stringify(payload, null, 2)}\n`
  saveBlob(new Blob([text], { type: 'application/json;charset=utf-8' }), filename)
}

async function exportAll() {
  busy.value = 'export-all'
  try {
    // 按当前 tab 导出（渠道 tab 含该渠道 + 公用条目）
    const data = await registerApi.exportDomainBlacklist(undefined, activeChannel.value)
    downloadJson(data, `domain-blacklist-${activeChannel.value}-${Date.now()}.json`)
    toast.success(`已导出「${channelLabel(activeChannel.value)}」黑名单 JSON`)
  } catch (error: any) {
    toast.error(error?.message || '导出失败')
  } finally {
    busy.value = ''
  }
}

async function exportGroup(providerRef: string) {
  busy.value = `export:${providerRef}`
  try {
    const data = await registerApi.exportDomainBlacklist(providerRef, activeChannel.value)
    const safe = providerRef.replace(/[^\w.-]+/g, '_')
    downloadJson(data, `domain-blacklist-${activeChannel.value}-${safe}-${Date.now()}.json`)
    toast.success('已导出本组 JSON')
  } catch (error: any) {
    toast.error(error?.message || '导出失败')
  } finally {
    busy.value = ''
  }
}

function triggerImport(providerRef?: string) {
  pendingImportProviderRef.value = providerRef
  const input = importInputRef.value
  if (!input) return
  input.value = ''
  input.click()
}

async function readJsonFile(file: File): Promise<unknown> {
  const text = await file.text()
  return JSON.parse(text)
}

async function onImportFileChange(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  const providerRef = pendingImportProviderRef.value
  pendingImportProviderRef.value = undefined
  if (!file) return

  let payload: unknown
  try {
    payload = await readJsonFile(file)
  } catch {
    toast.error('JSON 文件解析失败')
    input.value = ''
    return
  }

  const channelScope = activeChannel.value
  const channelName = channelLabel(channelScope)
  // 第一步：合并 or 否（否再问是否替换）；第二步取消 = 中止导入
  const merge = await confirmDialog.ask({
    title: providerRef ? `导入本组（${channelName}）` : `导入黑名单（${channelName}）`,
    message: `当前作用域：${channelName}。使用合并模式导入？选「否」可改用替换模式，或在下一步取消。`,
    confirmText: '合并导入',
    cancelText: '否，其它方式',
  })

  let mode: DomainBlacklistImportMode | null = null
  if (merge) {
    mode = 'merge'
  } else {
    const replace = await confirmDialog.ask({
      title: '替换导入',
      message: providerRef
        ? `将以文件内容替换「${providerRef}」在「${channelName}」下的黑名单（该组该渠道原有条目会被清空后写入；其它渠道不受影响）。确定继续？选取消则中止导入。`
        : `将以文件内容替换「${channelName}」渠道黑名单（仅清空该渠道条目后写入；其它渠道保留）。确定继续？选取消则中止导入。`,
      confirmText: '替换导入',
      cancelText: '取消导入',
    })
    if (!replace) {
      input.value = ''
      toast.info('已取消导入')
      return
    }
    mode = 'replace'
  }

  busy.value = providerRef ? `import:${providerRef}` : 'import-all'
  try {
    await registerApi.importDomainBlacklist({
      payload,
      mode,
      channel_id: channelScope,
      ...(providerRef ? { provider_ref: providerRef } : {}),
    })
    toast.success(mode === 'merge' ? '合并导入完成' : '替换导入完成')
    await refreshAfterMutation()
  } catch (error: any) {
    toast.error(error?.message || '导入失败')
  } finally {
    busy.value = ''
    input.value = ''
  }
}

onMounted(() => {
  void loadChannels()
  void loadList()
})

function switchChannel(channel: string) {
  if (activeChannel.value === channel) return
  activeChannel.value = channel
}

watch(activeChannel, () => {
  void loadList()
})
</script>

<style scoped>
.settings-list-row {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-start;
  justify-content: space-between;
  gap: 10px;
  border: 1px solid hsl(var(--border) / 0.9);
  border-radius: var(--radius);
  background: hsl(var(--background) / 0.4);
  padding: 10px 12px;
  font-size: 12px;
}

.settings-list-row--rule {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  align-items: center;
}

@media (min-width: 768px) {
  .settings-list-row--rule {
    grid-template-columns: minmax(0, 1fr) auto auto;
  }
}

html[data-theme='dark'] .settings-list-row {
  background: hsl(var(--background) / 0.55);
  border-color: hsl(var(--border));
}
</style>

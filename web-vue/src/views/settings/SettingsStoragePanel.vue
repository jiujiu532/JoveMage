<template>
  <div class="space-y-4">
    <div class="grid gap-4 xl:grid-cols-2">
      <!-- 存储模式与写入策略 -->
      <FormSection
        collapsible
        icon="mdi:folder-image"
        title="图片存储模式与写入策略"
        subtitle="控制新生成原图的保存位置与默认写入节点；所有图片均经网关严格鉴权访问。"
      >
        <div class="settings-block-stack">
          <section class="settings-block">
            <header class="settings-block__header">
              <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:harddisk" /></span>
              <div class="settings-block__headtext">
                <p class="settings-block__title">写入模式与默认目标</p>
                <p class="settings-block__desc">
                  支持仅本地、本地+WebDAV 双存储与 WebDAV 主存储三种模式；切换至仅本地不会清空已有节点配置。
                </p>
              </div>
            </header>

            <div class="space-y-3">
              <FormField label="存储模式">
                <GroupedSelectMenu
                  :model-value="imageStorage.mode"
                  :options="imageStorageModeOptions"
                  selected-indicator="none"
                  aria-label="图片存储模式"
                  block
                  @update:model-value="onModeChange"
                />
              </FormField>

              <div class="storage-callout storage-callout--info">
                <Icon icon="lucide:info" class="mt-0.5 h-4 w-4 shrink-0" />
                <p>
                  切换存储模式仅对<strong>新生成的图片</strong>生效，历史图片保持原位可读，不会自动上传或下载；如需同步历史图片，请前往「图片管理 → 存储管理」发起手动补传。
                </p>
              </div>

              <FormField label="默认写入节点">
                <template #label-extra>
                  <HelpTip text="启用双存储或 WebDAV 主存储时必须指定一个已启用的默认节点。切换默认节点仅影响新图，旧图与既有补传任务仍绑定原节点。" />
                </template>
                <GroupedSelectMenu
                  v-if="defaultNodeOptions.length > 0"
                  :model-value="imageStorage.default_node_id || ''"
                  :options="defaultNodeOptions"
                  placeholder="请选择默认写入节点"
                  selected-indicator="none"
                  aria-label="默认 WebDAV 写入节点"
                  block
                  @update:model-value="onDefaultNodeChange"
                />
                <div v-else class="rounded-sm border border-dashed border-border bg-muted/20 px-3 py-2 text-xs text-muted-foreground">
                  暂无可选 WebDAV 节点，请在下方「WebDAV 存储节点管理」中新增节点。
                </div>
              </FormField>

              <div v-if="needsRemoteNodeWarning" class="storage-callout storage-callout--danger">
                <Icon icon="lucide:circle-alert" class="mt-0.5 h-4 w-4 shrink-0" />
                <p>{{ defaultNodeWarningMessage }}</p>
              </div>

              <FormField label="对外公开访问前缀（可选）">
                <template #label-extra>
                  <HelpTip text="用于拼接网关返回的图片访问链接前缀，留空则默认使用当前网关地址或 base_url。图片始终经网关鉴权读取，绝不公开 WebDAV 直链或凭据。" />
                </template>
                <Input
                  v-model.trim="imageStorage.public_base_url"
                  block
                  placeholder="留空则默认使用当前网关地址或 base_url"
                />
                <p v-if="publicBaseUrlError" class="mt-1 text-[11px] font-medium text-rose-600 dark:text-rose-300">
                  {{ publicBaseUrlError }}
                </p>
              </FormField>
            </div>
          </section>
        </div>
      </FormSection>

      <!-- 独立保留策略与远端清理（Q4 & Q5） -->
      <FormSection
        collapsible
        icon="mdi:calendar-clock-outline"
        title="独立保留策略与远端清理"
        subtitle="本地原图、WebDAV 远端原图与缩略图缓存三项保留期彼此独立，0 表示永久保留。"
      >
        <div class="settings-block-stack">
          <section class="settings-block">
            <header class="settings-block__header">
              <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:clock-outline" /></span>
              <div class="settings-block__headtext">
                <p class="settings-block__title">三项独立保留天数（天）</p>
                <p class="settings-block__desc">
                  本地原图与缩略图默认 15 天，WebDAV 远端原图默认 0（永久保留）。
                </p>
              </div>
            </header>

            <div class="grid grid-cols-1 gap-3 sm:grid-cols-3">
              <FormField label="本地正式原图">
                <template #label-extra>
                  <HelpTip text="默认 15 天，填 0 表示永久保留。按图片原始创建时间起算；双存储模式下尚未可靠同步到远端的唯一本地正式副本受保护，不会被清理。" />
                </template>
                <Input
                  :model-value="localRetentionField.input.value"
                  type="number"
                  block
                  placeholder="15"
                  @update:model-value="localRetentionField.update"
                  @blur="localRetentionField.commit"
                />
                <p class="mt-1 text-[11px] leading-4 text-muted-foreground">
                  {{ formatRetentionHint(imageStorage.local_retention_days, '按创建时间起算') }}
                </p>
              </FormField>

              <FormField label="WebDAV 远端原图">
                <template #label-extra>
                  <HelpTip text="默认 0 表示永久保留，>0 为有限天数。按该副本首次上传并核验成功时间起算；重复同步、重试、复核与同版恢复均不重置起算点。" />
                </template>
                <Input
                  :model-value="webdavRetentionField.input.value"
                  type="number"
                  block
                  placeholder="0"
                  @update:model-value="webdavRetentionField.update"
                  @blur="webdavRetentionField.commit"
                />
                <p class="mt-1 text-[11px] leading-4 text-muted-foreground">
                  {{ formatRetentionHint(imageStorage.webdav_retention_days, '按首次核验成功时间起算') }}
                </p>
              </FormField>

              <FormField label="缩略图缓存">
                <template #label-extra>
                  <HelpTip text="默认 15 天，填 0 表示永久保留。按本地缩略图缓存生成时间起算，清理缩略图不影响原图与远端副本。" />
                </template>
                <Input
                  :model-value="thumbnailRetentionField.input.value"
                  type="number"
                  block
                  placeholder="15"
                  @update:model-value="thumbnailRetentionField.update"
                  @blur="thumbnailRetentionField.commit"
                />
                <p class="mt-1 text-[11px] leading-4 text-muted-foreground">
                  {{ formatRetentionHint(imageStorage.thumbnail_retention_days, '清理缩略图不影响原图') }}
                </p>
              </FormField>
            </div>

            <p class="mt-2.5 text-xs leading-5 text-muted-foreground">
              起算规则：WebDAV 远端保留期以每个远端副本<strong>首次上传并核验成功时间</strong>为准，重复同步、失败重试、状态复核及同版恢复均不重置或延长；即使关闭远端清理也会记录首次核验时间。
            </p>
          </section>

          <section class="settings-block">
            <header class="settings-block__header">
              <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:delete-clock-outline" /></span>
              <div class="settings-block__headtext">
                <p class="settings-block__title">WebDAV 远端过期自动清理</p>
                <p class="settings-block__desc">默认关闭；仅显式开启且设置有限天数后才会按确认归属记录执行远端清理。</p>
              </div>
            </header>

            <div class="settings-check-grid settings-check-grid--single">
              <div class="settings-check-item">
                <div class="settings-check-control">
                  <Checkbox
                    :model-value="Boolean(imageStorage.webdav_auto_cleanup)"
                    @update:model-value="imageStorage.webdav_auto_cleanup = Boolean($event)"
                  >
                    启用 WebDAV 远端过期自动清理
                  </Checkbox>
                  <HelpTip text="默认关闭。仅删除系统确认归属、拥有可信首次核验时间且已到期的远端副本，绝不扫描整个网盘目录批量删除。" />
                </div>
              </div>
            </div>

            <div v-if="imageStorage.webdav_auto_cleanup" class="mt-3 space-y-2">
              <div class="storage-callout storage-callout--warning">
                <Icon icon="lucide:triangle-alert" class="mt-0.5 h-4 w-4 shrink-0" />
                <div class="space-y-1">
                  <p class="font-semibold">风险提示：已开启 WebDAV 远端过期自动清理</p>
                  <p>
                    系统仅清理确认归属本系统、首次核验时间可信且已超过远端保留天数的远端副本，绝不误删未同步的唯一副本或待补传的唯一暂存件，也不会扫描网盘无关目录。
                  </p>
                </div>
              </div>

              <div v-if="imageStorage.webdav_retention_days <= 0" class="storage-callout storage-callout--info">
                <Icon icon="lucide:info" class="mt-0.5 h-4 w-4 shrink-0" />
                <p>
                  当前「WebDAV 远端原图」保留天数为 <strong>0（永久保留）</strong>；请设置大于 0 的有限天数，远端自动清理才会实际执行。
                </p>
              </div>
            </div>
            <p v-else class="mt-2.5 text-xs leading-5 text-muted-foreground">
              当前处于关闭状态：系统不会向任何 WebDAV 节点发送删除请求，待补传唯一暂存件与未同步唯一正式副本均受保护。
            </p>
          </section>
        </div>
      </FormSection>
    </div>

    <!-- 多 WebDAV 存储节点管理（Q3） -->
    <FormSection
      collapsible
      icon="mdi:server-network-outline"
      title="WebDAV 存储节点管理"
      subtitle="支持配置多个 WebDAV 节点并独立测试连接、启停与更新密码；历史图片与补传任务始终绑定原节点 ID。"
    >
      <template #actions>
        <Button size="xs" variant="primary" @click="openCreateNodeModal">
          新增节点
        </Button>
      </template>

      <div class="settings-block-stack">
        <section class="settings-block">
          <div class="mb-3 flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
            <p class="leading-5">
              已配置 <strong class="text-foreground">{{ imageStorage.nodes.length }}</strong> 个节点（已启用
              <strong class="text-foreground">{{ enabledNodeCount }}</strong> 个）。停用节点仅暂停该节点传输与回读，绝不向其他节点转发图片或凭据；若节点仍有关联图片或待补传任务，保存设置时将拒绝删除。
            </p>
          </div>

          <StateBlock
            v-if="imageStorage.nodes.length === 0"
            compact
            dashed
            title="暂未配置 WebDAV 节点"
            description="仅本地模式无需配置节点；如需启用双存储或 WebDAV 主存储，请点击右上角「新增节点」配置远端地址与凭据。"
          />

          <div v-else class="space-y-2.5">
            <div
              v-for="node in imageStorage.nodes"
              :key="node.id"
              class="settings-list-row settings-list-row--lg gap-3"
            >
              <div class="flex w-full flex-col gap-3 lg:flex-row lg:items-start lg:justify-between">
                <div class="min-w-0 flex-1 space-y-1.5">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <p class="truncate text-sm font-semibold text-foreground">{{ node.name || node.id }}</p>
                    <code class="rounded-sm border border-border bg-muted/40 px-2 py-0.5 font-mono text-[11px] text-foreground">
                      {{ node.id }}
                    </code>
                    <StateBadge
                      v-if="imageStorage.default_node_id === node.id"
                      tone="info"
                      size="xs"
                    >
                      默认写入
                    </StateBadge>
                    <StateBadge
                      :tone="node.enabled ? 'success' : 'muted'"
                      size="xs"
                    >
                      {{ node.enabled ? '已启用' : '已停用' }}
                    </StateBadge>
                    <MetaChip
                      v-if="node.password"
                      size="xs"
                      tone="warning"
                    >
                      新密码待保存
                    </MetaChip>
                    <MetaChip
                      v-else-if="node.has_password"
                      size="xs"
                      tone="success"
                    >
                      密码已配置
                    </MetaChip>
                    <MetaChip
                      v-else
                      size="xs"
                      tone="muted"
                    >
                      未设密码
                    </MetaChip>
                  </div>

                  <div class="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
                    <span class="min-w-0 break-all">
                      地址：<code class="font-mono text-foreground">{{ node.url || '-' }}</code>
                    </span>
                    <span class="min-w-0 break-all">
                      根目录：<code class="font-mono text-foreground">{{ node.root_path || 'jovemage/images' }}</code>
                    </span>
                    <span>
                      用户名：<span class="text-foreground">{{ node.username || '未填写' }}</span>
                    </span>
                  </div>

                  <div
                    v-if="nodeTestResults[node.id]"
                    class="settings-result-box !mt-2 text-xs"
                  >
                    <p :class="nodeTestResults[node.id].ok ? 'settings-tone-ok font-medium' : 'settings-tone-bad font-medium'">
                      {{ nodeTestResults[node.id].ok ? '连接测试成功' : '连接测试失败' }}
                      <template v-if="nodeTestResults[node.id].status_code">
                        · HTTP {{ nodeTestResults[node.id].status_code }}
                      </template>
                      <template v-if="typeof nodeTestResults[node.id].root_exists === 'boolean'">
                        · 根目录{{ nodeTestResults[node.id].root_exists ? '已存在' : '待创建' }}
                      </template>
                      <template v-if="typeof nodeTestResults[node.id].latency_ms === 'number'">
                        · {{ nodeTestResults[node.id].latency_ms }} ms
                      </template>
                    </p>
                    <p v-if="nodeTestResults[node.id].message" class="mt-0.5 text-muted-foreground">
                      {{ nodeTestResults[node.id].message }}
                    </p>
                  </div>
                </div>

                <div class="flex shrink-0 flex-wrap items-center gap-2">
                  <Button
                    size="xs"
                    variant="outline"
                    :disabled="testingNodeId === node.id"
                    @click="testExistingNode(node)"
                  >
                    {{ testingNodeId === node.id ? '测试中...' : '测试连接' }}
                  </Button>
                  <Button
                    v-if="imageStorage.default_node_id !== node.id"
                    size="xs"
                    variant="outline"
                    :disabled="!node.enabled"
                    @click="setDefaultNode(node)"
                  >
                    设为默认
                  </Button>
                  <Button
                    size="xs"
                    variant="outline"
                    @click="toggleNodeEnabled(node)"
                  >
                    {{ node.enabled ? '停用' : '启用' }}
                  </Button>
                  <Button
                    size="xs"
                    variant="outline"
                    @click="openEditNodeModal(node)"
                  >
                    编辑
                  </Button>
                  <Button
                    size="xs"
                    variant="outline"
                    root-class="text-rose-600"
                    @click="confirmRemoveNode(node)"
                  >
                    删除
                  </Button>
                </div>
              </div>
            </div>
          </div>

          <p v-if="imageStorage.nodes.length > 0" class="mt-3 text-xs leading-5 text-muted-foreground">
            提示：节点变更（新增、编辑、启停、切换默认或删除）需点击页面右上角「保存设置」后落盘生效；若节点已有关联图片，变更存储位置请通过「新增节点」完成。
          </p>
        </section>
      </div>
    </FormSection>

    <!-- 新增 / 编辑 WebDAV 节点弹窗 -->
    <ModalShell
      :open="nodeModalOpen"
      max-width="36rem"
      :z-index="135"
      close-on-backdrop
      @close="closeNodeModal"
    >
      <ModalHeader
        :title="nodeModalMode === 'create' ? '新增 WebDAV 存储节点' : '编辑 WebDAV 存储节点'"
        :subtitle="nodeModalMode === 'create'
          ? '为新节点分配稳定 ID 并填写 WebDAV 连接参数；测试连接不会修改默认节点或触发历史同步。'
          : '节点 ID 创建后保持稳定，未填写新密码时将保留已保存密码且绝不回显原值。'"
        :close-disabled="modalTesting"
        :bordered="false"
        @close="closeNodeModal"
      />

      <ModalBody class="space-y-3">
        <div class="grid grid-cols-1 gap-3 md:grid-cols-2">
          <FormField label="节点 ID（稳定标识）">
            <template #label-extra>
              <HelpTip text="仅支持字母、数字、中划线与下划线。历史图片副本与补传任务通过该 ID 绑定目标节点，创建后不可修改。" />
            </template>
            <Input
              v-model.trim="nodeDraft.id"
              block
              root-class="font-mono"
              placeholder="例如：webdav-main"
              :disabled="nodeModalMode === 'edit' || modalTesting"
            />
          </FormField>

          <FormField label="节点名称">
            <Input
              v-model.trim="nodeDraft.name"
              block
              placeholder="例如：主网盘 / NAS WebDAV"
              :disabled="modalTesting"
            />
          </FormField>
        </div>

        <FormField label="WebDAV 服务地址（URL）">
          <Input
            v-model.trim="nodeDraft.url"
            block
            root-class="font-mono"
            placeholder="https://dav.example.com/dav"
            :disabled="modalTesting"
          />
        </FormField>

        <FormField label="存储根目录（Root Path）">
          <template #label-extra>
            <HelpTip text="相对 WebDAV 服务根地址的子目录路径，默认 jovemage/images；上传路径均限制在该目录内。" />
          </template>
          <Input
            v-model.trim="nodeDraft.root_path"
            block
            root-class="font-mono"
            placeholder="jovemage/images"
            :disabled="modalTesting"
          />
          <p v-if="modalRootPathInstantError" class="mt-1 text-[11px] font-medium text-rose-600 dark:text-rose-300">
            {{ modalRootPathInstantError }}
          </p>
        </FormField>

        <div v-if="nodeModalMode === 'edit'" class="storage-callout storage-callout--info">
          <Icon icon="lucide:info" class="mt-0.5 h-4 w-4 shrink-0" />
          <p>
            提示：若该节点已有关联图片，变更实际存储位置（地址或根目录）请通过「新增节点」完成，避免已有历史图片指向无关目录。
          </p>
        </div>

        <div class="grid grid-cols-1 gap-3 md:grid-cols-2">
          <FormField label="用户名">
            <Input
              v-model.trim="nodeDraft.username"
              block
              autocomplete="off"
              placeholder="WebDAV 用户名"
              :disabled="modalTesting"
            />
          </FormField>

          <FormField label="密码">
            <Input
              v-model="nodeDraft.password"
              type="password"
              block
              autocomplete="new-password"
              :placeholder="nodeDraft.has_password ? '已保存，留空则沿用原密码' : '请输入 WebDAV 密码'"
              :disabled="modalTesting"
            />
            <p v-if="requiresPasswordReentry" class="mt-1 text-[11px] font-medium text-amber-600 dark:text-amber-300">
              修改 WebDAV 地址后请重新输入密码（禁止跨源借用已保存凭据）。
            </p>
            <p v-else-if="hasUsernameChangedWithSavedPassword" class="mt-1 text-[11px] font-medium text-amber-600 dark:text-amber-300">
              用户名已变更，若新账号密码不同请同步输入新密码（留空将继续沿用原已保存密码）
            </p>
            <p v-else-if="nodeDraft.has_password && !nodeDraft.password" class="mt-1 text-[11px] text-muted-foreground">
              已配置密码（系统绝不回显）；留空保存将保留原密码。
            </p>
          </FormField>
        </div>

        <div class="settings-check-grid settings-check-grid--single">
          <div class="settings-check-item">
            <div class="settings-check-control">
              <Checkbox v-model="nodeDraft.enabled" :disabled="modalTesting">
                启用该 WebDAV 节点
              </Checkbox>
              <HelpTip text="停用后将暂停该节点的上传与回读，重启也不会把任务转发给其他节点。" />
            </div>
          </div>
        </div>

        <div v-if="modalValidationError" class="storage-callout storage-callout--danger">
          <Icon icon="lucide:circle-alert" class="mt-0.5 h-4 w-4 shrink-0" />
          <p>{{ modalValidationError }}</p>
        </div>

        <div v-if="modalTestResult" class="settings-result-box !mt-1 text-xs">
          <p :class="modalTestResult.ok ? 'settings-tone-ok font-medium' : 'settings-tone-bad font-medium'">
            {{ modalTestResult.ok ? '连接测试成功' : '连接测试失败' }}
            <template v-if="modalTestResult.status_code"> · HTTP {{ modalTestResult.status_code }}</template>
            <template v-if="typeof modalTestResult.root_exists === 'boolean'">
              · 根目录{{ modalTestResult.root_exists ? '已存在' : '待创建' }}
            </template>
            <template v-if="typeof modalTestResult.latency_ms === 'number'">
              · {{ modalTestResult.latency_ms }} ms
            </template>
          </p>
          <p v-if="modalTestResult.message" class="mt-0.5 text-muted-foreground">
            {{ modalTestResult.message }}
          </p>
        </div>
      </ModalBody>

      <ModalFooter align="between" :bordered="false">
        <Button
          size="sm"
          variant="outline"
          :disabled="modalTesting"
          @click="testModalNode"
        >
          {{ modalTesting ? '测试中...' : '测试连接' }}
        </Button>
        <div class="flex items-center gap-2">
          <Button size="sm" variant="outline" :disabled="modalTesting" @click="closeNodeModal">
            取消
          </Button>
          <Button size="sm" variant="primary" :disabled="modalTesting" @click="submitNodeModal">
            {{ nodeModalMode === 'create' ? '确认添加' : '保存节点修改' }}
          </Button>
        </div>
      </ModalFooter>
    </ModalShell>
  </div>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { Icon } from '@iconify/vue'
import { Button, Checkbox, FormField, HelpTip, Input } from 'nanocat-ui'
import {
  settingsApi,
  validatePublicBaseUrl,
  validateWebDAVPathSegment,
  validateWebDAVRootPath as checkWebDAVRootPath,
  type WebDAVTestResponse,
} from '@/api/settings'
import FormSection from '@/components/ai/FormSection.vue'
import MetaChip from '@/components/ai/MetaChip.vue'
import ModalBody from '@/components/ai/ModalBody.vue'
import ModalFooter from '@/components/ai/ModalFooter.vue'
import ModalHeader from '@/components/ai/ModalHeader.vue'
import ModalShell from '@/components/ai/ModalShell.vue'
import StateBadge from '@/components/ai/StateBadge.vue'
import StateBlock from '@/components/ai/StateBlock.vue'
import GroupedSelectMenu from '@/components/ui/GroupedSelectMenu.vue'
import { useConfirmDialog } from '@/composables/useConfirmDialog'
import { useToast } from '@/composables/useToast'
import { sanitizeSyncError } from '@/lib/mediaReplica'
import type { ImageStorageSettings, Settings, WebDAVStorageNode } from '@/types/api'

type AiReviewSettings = Settings['ai_review']

const props = defineProps<{
  imageStorage: ImageStorageSettings
  aiReview?: AiReviewSettings
  requireSavedSettings?: (actionLabel: string) => boolean
}>()

const toast = useToast()
const confirmDialog = useConfirmDialog()

const imageStorageModeOptions = [
  { label: '仅本地存储（data/images）', value: 'local' },
  { label: '双存储（本地正式原图 + 后台异步同步 WebDAV）', value: 'both' },
  { label: 'WebDAV 主存储（失败自动本地私有暂存并后台补传）', value: 'webdav' },
]

const modeShortLabel = computed(() => {
  if (props.imageStorage.mode === 'both') return '双存储（both）'
  if (props.imageStorage.mode === 'webdav') return 'WebDAV 主存储（webdav）'
  return '仅本地存储（local）'
})

const enabledNodeCount = computed(() => (
  props.imageStorage.nodes.filter((node) => node.enabled).length
))

const defaultNodeOptions = computed(() => {
  const options = props.imageStorage.nodes.map((node) => ({
    label: node.enabled
      ? `${node.name || node.id}（${node.id}）`
      : `${node.name || node.id}（${node.id} · 已停用）`,
    value: node.id,
    disabled: !node.enabled,
  }))
  if (props.imageStorage.default_node_id && !options.some((item) => item.value === props.imageStorage.default_node_id)) {
    options.unshift({
      label: `${props.imageStorage.default_node_id}（未找到节点）`,
      value: props.imageStorage.default_node_id,
      disabled: true,
    })
  }
  return options
})

function nodeHasConfiguredPassword(node: WebDAVStorageNode | null | undefined): boolean {
  if (!node) return false
  return Boolean(node.password.trim() || node.has_password)
}

const selectedDefaultNode = computed(() => {
  const id = String(props.imageStorage.default_node_id || '').trim()
  if (!id) return null
  return props.imageStorage.nodes.find((item) => item.id === id) || null
})

const hasValidDefaultNode = computed(() => {
  const node = selectedDefaultNode.value
  return Boolean(node && node.enabled && node.url.trim() && nodeHasConfiguredPassword(node))
})

const defaultNodeWarningMessage = computed(() => {
  if (props.imageStorage.mode === 'local') return ''
  const node = selectedDefaultNode.value
  if (!node || !node.enabled || !node.url.trim()) {
    return `当前处于 ${modeShortLabel.value} 模式，但未选择已启用的默认 WebDAV 写入节点。请先新增或启用节点并设为默认，否则保存配置将被拒绝（系统不会静默回退至仅本地模式）。`
  }
  if (!nodeHasConfiguredPassword(node)) {
    return `当前默认写入节点「${node.name || node.id}」尚未配置 WebDAV 密码，请点击该节点「编辑」填写密码后再保存设置。`
  }
  return ''
})

const needsRemoteNodeWarning = computed(() => (
  props.imageStorage.mode !== 'local' && !hasValidDefaultNode.value
))

const publicBaseUrlError = computed(() => (
  validatePublicBaseUrl(props.imageStorage.public_base_url)
))

function createRetentionField(
  getter: () => number,
  setter: (value: number) => void,
  fallback: number,
) {
  const input = ref('')

  watch(getter, (value) => {
    const normalized = Number.isFinite(Number(value)) ? Math.max(0, Math.trunc(Number(value))) : fallback
    const next = String(normalized)
    if (input.value !== next) {
      input.value = next
    }
  }, { immediate: true })

  const update = (value: string) => {
    input.value = value
    const trimmed = value.trim()
    if (trimmed === '') return
    const parsed = Number(trimmed)
    if (!Number.isFinite(parsed)) return
    setter(Math.max(0, Math.trunc(parsed)))
  }

  const commit = () => {
    const trimmed = input.value.trim()
    const parsed = trimmed === '' ? fallback : Number(trimmed)
    const next = Number.isFinite(parsed) ? Math.max(0, Math.trunc(parsed)) : fallback
    setter(next)
    input.value = String(next)
  }

  return { input, update, commit }
}

const localRetentionField = createRetentionField(
  () => props.imageStorage.local_retention_days ?? 15,
  (value) => { props.imageStorage.local_retention_days = value },
  15,
)

const webdavRetentionField = createRetentionField(
  () => props.imageStorage.webdav_retention_days ?? 0,
  (value) => { props.imageStorage.webdav_retention_days = value },
  0,
)

const thumbnailRetentionField = createRetentionField(
  () => props.imageStorage.thumbnail_retention_days ?? 15,
  (value) => { props.imageStorage.thumbnail_retention_days = value },
  15,
)

function formatRetentionHint(days: number | undefined, suffix: string): string {
  const value = Number.isFinite(Number(days)) ? Math.max(0, Math.trunc(Number(days))) : 0
  return value === 0 ? `永久保留 · ${suffix}` : `保留 ${value} 天 · ${suffix}`
}

function unwrapSingleSelect(value: string | string[]): string {
  return String(Array.isArray(value) ? (value[0] ?? '') : value).trim()
}

function onModeChange(value: string | string[]) {
  const raw = unwrapSingleSelect(value).toLowerCase()
  if (raw === 'both' || raw === 'webdav') {
    props.imageStorage.mode = raw
    props.imageStorage.enabled = true
    // 若尚未指定默认节点且存在已启用节点，顺手预选首个已启用节点，不覆盖已有绑定
    if (!props.imageStorage.default_node_id) {
      const firstEnabled = props.imageStorage.nodes.find((node) => node.enabled)
      if (firstEnabled) {
        props.imageStorage.default_node_id = firstEnabled.id
      }
    }
    return
  }
  // Q2：切回 local 仅关闭新图远端写入，绝不清空既有 nodes 与 default_node_id
  props.imageStorage.mode = 'local'
  props.imageStorage.enabled = false
}

function onDefaultNodeChange(value: string | string[]) {
  const nextId = unwrapSingleSelect(value)
  if (!nextId) return
  const target = props.imageStorage.nodes.find((node) => node.id === nextId)
  if (target && !target.enabled) {
    toast.warning('已停用的节点不能设为默认写入节点，请先启用该节点。')
    return
  }
  props.imageStorage.default_node_id = nextId
}

// 节点连接测试状态（按 node.id 隔离记录，不改变默认节点，不触发历史上传）
const testingNodeId = ref('')
const nodeTestResults = reactive<Record<string, WebDAVTestResponse>>({})

function normalizeRootPath(raw: string): string {
  return String(raw || '').trim().replace(/^\/+|\/+$/g, '') || 'jovemage/images'
}

function normalizeNodeUrl(raw: string): string {
  return String(raw || '').trim().replace(/\/+$/, '')
}

function extractUrlOrigin(raw: string): string {
  const trimmed = String(raw || '').trim()
  if (!trimmed) return ''
  try {
    const parsed = new URL(trimmed)
    const protocol = parsed.protocol.toLowerCase()
    if ((protocol !== 'http:' && protocol !== 'https:') || !parsed.hostname) return ''
    return parsed.origin.toLowerCase()
  } catch {
    return ''
  }
}

function validateWebDAVUrl(raw: string): string {
  const trimmed = String(raw || '').trim()
  if (!trimmed) return '请填写 WebDAV 服务地址（URL）。'
  if (/\s/.test(trimmed)) return 'WebDAV 服务地址不能包含空白字符。'
  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    return 'WebDAV 服务地址须为有效的 http:// 或 https:// 地址。'
  }
  const protocol = parsed.protocol.toLowerCase()
  if ((protocol !== 'http:' && protocol !== 'https:') || !parsed.hostname) {
    return 'WebDAV 服务地址仅支持包含有效主机名的 http:// 或 https:// 地址。'
  }
  if (parsed.username || parsed.password) {
    return 'WebDAV 服务地址不允许内嵌用户名或密码，请通过下方凭据输入框填写。'
  }
  if (parsed.search || trimmed.includes('?')) {
    return 'WebDAV 服务地址不允许包含查询参数（?）。'
  }
  if (parsed.hash || trimmed.includes('#')) {
    return 'WebDAV 服务地址不允许包含片段标识（#）。'
  }
  const schemeSep = trimmed.indexOf('://')
  const afterScheme = schemeSep >= 0 ? trimmed.slice(schemeSep + 3) : ''
  const authority = afterScheme.split('/')[0] || ''
  if (authority.includes('@')) {
    return 'WebDAV 服务地址不允许内嵌用户名或密码，请通过下方凭据输入框填写。'
  }
  const pathStart = afterScheme.indexOf('/')
  const rawPath = pathStart >= 0 ? afterScheme.slice(pathStart) : ''
  for (const candidate of [rawPath, parsed.pathname]) {
    if (!candidate || candidate === '/') continue
    if (candidate.includes('\\')) {
      return 'WebDAV 服务地址路径不允许包含反斜杠（\\）。'
    }
    if (candidate.includes('//')) {
      return 'WebDAV 服务地址路径不允许包含双斜杠（//）或空路径段。'
    }
    const lower = candidate.toLowerCase()
    if (
      lower.includes('%2f') ||
      lower.includes('%5c') ||
      lower.includes('%00') ||
      lower.includes('%3f') ||
      lower.includes('%23') ||
      lower.includes('%2e%2e')
    ) {
      return 'WebDAV 服务地址路径不允许包含编码路径分隔符或编码相对路径。'
    }
    const segTrimmed = candidate.replace(/^\/+|\/+$/g, '')
    if (!segTrimmed) continue
    for (const seg of segTrimmed.split('/')) {
      const segErr = validateWebDAVPathSegment(seg, 'WebDAV 服务地址路径')
      if (segErr) return segErr
    }
  }
  return ''
}

function validateWebDAVRootPath(raw: string): string {
  return checkWebDAVRootPath(raw)
}

async function testExistingNode(node: WebDAVStorageNode) {
  const urlErr = validateWebDAVUrl(node.url)
  if (urlErr) {
    toast.error(urlErr)
    return
  }
  const rootErr = validateWebDAVRootPath(node.root_path)
  if (rootErr) {
    toast.error(rootErr)
    return
  }
  testingNodeId.value = node.id
  try {
    const result = await settingsApi.testWebDAVNode({
      node_id: node.id,
      url: normalizeNodeUrl(node.url),
      root_path: normalizeRootPath(node.root_path),
      username: node.username.trim(),
      ...(node.password ? { password: node.password } : {}),
    })
    const safeResult: WebDAVTestResponse = {
      ...result,
      message: sanitizeSyncError(result.message),
    }
    nodeTestResults[node.id] = safeResult
    if (safeResult.ok) {
      toast.success(`节点「${node.name || node.id}」连接测试成功`)
    } else {
      toast.error(safeResult.message || `节点「${node.name || node.id}」连接测试失败`)
    }
  } catch (error: any) {
    const message = sanitizeSyncError(error?.message) || '连接测试请求失败'
    nodeTestResults[node.id] = { ok: false, message }
    toast.error(message)
  } finally {
    if (testingNodeId.value === node.id) {
      testingNodeId.value = ''
    }
  }
}

function setDefaultNode(node: WebDAVStorageNode) {
  if (!node.enabled) {
    toast.warning('请先启用该节点，再设为默认写入节点。')
    return
  }
  props.imageStorage.default_node_id = node.id
  toast.success(`已将「${node.name || node.id}」设为默认写入节点（请点击「保存设置」生效）`)
}

function toggleNodeEnabled(node: WebDAVStorageNode) {
  const nextEnabled = !node.enabled
  node.enabled = nextEnabled
  if (!nextEnabled && props.imageStorage.mode !== 'local' && props.imageStorage.default_node_id === node.id) {
    toast.warning('已停用当前默认写入节点：该节点将暂停传输，如需继续使用远端写入请先切换其他已启用节点为默认。')
  }
}

async function confirmRemoveNode(node: WebDAVStorageNode) {
  const isDefault = props.imageStorage.default_node_id === node.id
  const confirmed = await confirmDialog.ask({
    title: '删除 WebDAV 存储节点',
    message: `确定从配置中移除节点「${node.name || node.id}」（ID: ${node.id}）吗？\n\n注意：如果该节点仍有关联图片或待补传任务，保存设置时服务端会拒绝删除以保护既有副本引用；若需更换存储位置，请通过「新增节点」迁移新图写入。${isDefault ? '\n\n该节点当前为默认写入节点，移除后需重新指定默认节点或切换回本地模式。' : ''}`,
    confirmText: '确认移除',
    cancelText: '取消',
  })
  if (!confirmed) return

  const index = props.imageStorage.nodes.findIndex((item) => item.id === node.id)
  if (index >= 0) {
    props.imageStorage.nodes.splice(index, 1)
  }
  if (isDefault) {
    props.imageStorage.default_node_id = ''
  }
  delete nodeTestResults[node.id]
  toast.success(`已从草稿中移除节点「${node.name || node.id}」，请点击「保存设置」提交生效。`)
}

// 新增 / 编辑节点弹窗状态
const nodeModalOpen = ref(false)
const nodeModalMode = ref<'create' | 'edit'>('create')
const editingOriginalId = ref('')
const editingOriginalOrigin = ref('')
const editingOriginalUsername = ref('')
const savedNodeOriginMap = new Map<string, string>()
const savedNodeUsernameMap = new Map<string, string>()
const modalTesting = ref(false)
const modalValidationError = ref('')
const modalTestResult = ref<WebDAVTestResponse | null>(null)

watch(
  () => props.imageStorage.nodes,
  (nodes) => {
    // 仅在 props.imageStorage.nodes 引用整体替换（加载/保存/重置）时刷新服务端原始 origin 与 username
    savedNodeOriginMap.clear()
    savedNodeUsernameMap.clear()
    for (const node of nodes || []) {
      const id = String(node.id || '').trim()
      if (!id) continue
      if (node.has_password && !node.password.trim()) {
        const origin = extractUrlOrigin(node.url)
        if (origin) {
          savedNodeOriginMap.set(id, origin)
        }
        savedNodeUsernameMap.set(id, String(node.username || '').trim())
      }
    }
  },
  { immediate: true, deep: false },
)

const nodeDraft = reactive<WebDAVStorageNode>({
  id: '',
  name: '',
  url: '',
  root_path: 'jovemage/images',
  username: '',
  password: '',
  has_password: false,
  enabled: true,
})

const modalRootPathInstantError = computed(() => (
  validateWebDAVRootPath(nodeDraft.root_path)
))

const requiresPasswordReentry = computed(() => {
  if (nodeModalMode.value !== 'edit') return false
  if (!nodeDraft.has_password || nodeDraft.password.trim()) return false
  if (!editingOriginalOrigin.value) return false
  const currentOrigin = extractUrlOrigin(nodeDraft.url)
  return Boolean(currentOrigin && currentOrigin !== editingOriginalOrigin.value)
})

const hasUsernameChangedWithSavedPassword = computed(() => {
  if (nodeModalMode.value !== 'edit') return false
  if (!nodeDraft.has_password || Boolean(nodeDraft.password.trim())) return false
  if (requiresPasswordReentry.value) return false
  return nodeDraft.username.trim() !== editingOriginalUsername.value
})

function generateStableNodeId(): string {
  const existing = new Set(props.imageStorage.nodes.map((node) => node.id.toLowerCase()))
  for (let idx = 1; idx <= 999; idx += 1) {
    const candidate = `webdav-${idx}`
    if (!existing.has(candidate)) return candidate
  }
  return `webdav-${Date.now().toString(36)}`
}

function resetModalState() {
  modalValidationError.value = ''
  modalTestResult.value = null
  editingOriginalId.value = ''
  editingOriginalOrigin.value = ''
  editingOriginalUsername.value = ''
}

function openCreateNodeModal() {
  resetModalState()
  nodeModalMode.value = 'create'
  nodeDraft.id = generateStableNodeId()
  nodeDraft.name = ''
  nodeDraft.url = ''
  nodeDraft.root_path = 'jovemage/images'
  nodeDraft.username = ''
  nodeDraft.password = ''
  nodeDraft.has_password = false
  nodeDraft.enabled = true
  nodeModalOpen.value = true
}

function openEditNodeModal(node: WebDAVStorageNode) {
  resetModalState()
  nodeModalMode.value = 'edit'
  editingOriginalId.value = node.id
  editingOriginalOrigin.value = savedNodeOriginMap.get(node.id) || extractUrlOrigin(node.url)
  editingOriginalUsername.value = savedNodeUsernameMap.has(node.id)
    ? (savedNodeUsernameMap.get(node.id) ?? '')
    : String(node.username || '').trim()
  nodeDraft.id = node.id
  nodeDraft.name = node.name
  nodeDraft.url = node.url
  nodeDraft.root_path = node.root_path || 'jovemage/images'
  nodeDraft.username = node.username
  // 不回显已保存密码；仅保留本次未保存的新输入（如有）
  nodeDraft.password = node.password || ''
  nodeDraft.has_password = Boolean(node.has_password)
  nodeDraft.enabled = Boolean(node.enabled)
  nodeModalOpen.value = true
}

function closeNodeModal() {
  if (modalTesting.value) return
  nodeModalOpen.value = false
  resetModalState()
}

function validateNodeConnectionFields(): string {
  const urlErr = validateWebDAVUrl(nodeDraft.url)
  if (urlErr) return urlErr
  const rootErr = validateWebDAVRootPath(nodeDraft.root_path)
  if (rootErr) return rootErr
  if (requiresPasswordReentry.value) {
    return '修改 WebDAV 地址后请重新输入密码'
  }
  return ''
}

function validateNodeDraft(): string {
  const id = nodeDraft.id.trim()
  if (!id) return '请填写节点 ID。'
  if (!/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/.test(id)) {
    return '节点 ID 须以字母或数字开头，仅支持字母、数字、中划线（-）与下划线（_），最多 64 位。'
  }
  if (nodeModalMode.value === 'create') {
    const duplicate = props.imageStorage.nodes.some((item) => item.id.toLowerCase() === id.toLowerCase())
    if (duplicate) return `节点 ID「${id}」已存在，请使用其他稳定标识。`
  }
  return validateNodeConnectionFields()
}

async function testModalNode() {
  modalValidationError.value = ''
  const validationErr = validateNodeConnectionFields()
  if (validationErr) {
    modalValidationError.value = validationErr
    return
  }
  const url = normalizeNodeUrl(nodeDraft.url)
  modalTesting.value = true
  modalTestResult.value = null
  try {
    const result = await settingsApi.testWebDAVNode({
      ...(nodeModalMode.value === 'edit' && editingOriginalId.value ? { node_id: editingOriginalId.value } : {}),
      url,
      root_path: normalizeRootPath(nodeDraft.root_path),
      username: nodeDraft.username.trim(),
      ...(nodeDraft.password ? { password: nodeDraft.password } : {}),
    })
    modalTestResult.value = {
      ...result,
      message: sanitizeSyncError(result.message),
    }
    if (modalTestResult.value.ok) {
      toast.success('WebDAV 连接测试成功')
    } else {
      toast.error(modalTestResult.value.message || 'WebDAV 连接测试失败')
    }
  } catch (error: any) {
    const message = sanitizeSyncError(error?.message) || '连接测试请求失败'
    modalTestResult.value = { ok: false, message }
    toast.error(message)
  } finally {
    modalTesting.value = false
  }
}

function submitNodeModal() {
  const err = validateNodeDraft()
  if (err) {
    modalValidationError.value = err
    return
  }

  const normalizedNode: WebDAVStorageNode = {
    id: nodeDraft.id.trim(),
    name: nodeDraft.name.trim() || nodeDraft.id.trim(),
    url: normalizeNodeUrl(nodeDraft.url),
    root_path: normalizeRootPath(nodeDraft.root_path),
    username: nodeDraft.username.trim(),
    password: nodeDraft.password.trim(),
    has_password: Boolean(nodeDraft.has_password),
    enabled: Boolean(nodeDraft.enabled),
  }

  if (nodeModalMode.value === 'create') {
    props.imageStorage.nodes.push(normalizedNode)
    if (!props.imageStorage.default_node_id && normalizedNode.enabled) {
      props.imageStorage.default_node_id = normalizedNode.id
    }
    if (modalTestResult.value) {
      nodeTestResults[normalizedNode.id] = { ...modalTestResult.value }
    }
    toast.success(`已添加节点「${normalizedNode.name}」，请点击右上角「保存设置」生效。`)
  } else {
    const idx = props.imageStorage.nodes.findIndex((item) => item.id === editingOriginalId.value)
    if (idx >= 0) {
      props.imageStorage.nodes[idx] = normalizedNode
    }
    if (modalTestResult.value) {
      nodeTestResults[normalizedNode.id] = { ...modalTestResult.value }
    }
    toast.success(`已更新节点「${normalizedNode.name}」，请点击右上角「保存设置」生效。`)
  }

  nodeModalOpen.value = false
  resetModalState()
}
</script>

<style scoped>
.storage-callout {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  border-radius: var(--radius);
  padding: 10px 12px;
  font-size: 0.75rem;
  line-height: 1.5;
}

.storage-callout--info {
  border: 1px solid hsl(var(--tone-info-border, var(--border)) / 0.55);
  background: hsl(var(--tone-info-bg, var(--muted)) / 0.55);
  color: hsl(var(--foreground));
}

.storage-callout--warning {
  border: 1px solid hsl(var(--tone-warning-border, 38 92% 50%) / 0.6);
  background: hsl(var(--tone-warning-bg, 48 96% 89%) / 0.55);
  color: hsl(var(--tone-warning-foreground, var(--foreground)));
}

.storage-callout--danger {
  border: 1px solid hsl(var(--tone-error-border, 0 84% 60%) / 0.55);
  background: hsl(var(--tone-error-bg, 0 93% 94%) / 0.75);
  color: hsl(var(--tone-error-foreground, var(--destructive)));
}

html[data-theme='dark'] .storage-callout--info {
  background: color-mix(in srgb, var(--bauhaus-blue, #3d8fd9) 14%, transparent);
  border-color: color-mix(in srgb, var(--bauhaus-blue, #3d8fd9) 42%, transparent);
}

html[data-theme='dark'] .storage-callout--warning {
  background: hsl(38 70% 18% / 0.55);
  border-color: hsl(38 80% 45% / 0.55);
  color: hsl(42 95% 82%);
}

html[data-theme='dark'] .storage-callout--danger {
  background: hsl(0 60% 20% / 0.55);
  border-color: hsl(0 75% 50% / 0.55);
  color: hsl(0 90% 84%);
}
</style>

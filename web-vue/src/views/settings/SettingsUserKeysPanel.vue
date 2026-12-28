<template>
  <PagePanel class="space-y-4">
    <div class="settings-page-head">
      <div class="settings-page-head__main">
        <span class="settings-page-head__icon" aria-hidden="true"><Icon icon="mdi:key-variant" /></span>
        <div class="min-w-0">
          <p class="ui-section-title">API 密钥</p>
          <p class="mt-1 text-xs text-muted-foreground">
            签发与管理供外部程序调用 <code class="font-mono text-foreground">/v1/*</code> 图片网关的无角色独立密钥；支持按密钥限定渠道范围、线路权限、单密钥 IP/CIDR 黑白名单、启停、轮换凭据与独立调用统计。
            <RouterLink
              to="/settings/security"
              class="ml-1 font-medium text-primary underline-offset-2 hover:underline"
            >
              管理全局 IP 访问控制与可信反代 →
            </RouterLink>
          </p>
        </div>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <Button size="sm" variant="outline" :disabled="keysLoading || Boolean(keyBusy)" @click="loadKeys()">
          {{ keysLoading ? '刷新中...' : '刷新列表' }}
        </Button>
        <Button
          size="sm"
          variant="primary"
          :disabled="keysLoading || Boolean(keyBusy) || !hasValidKeysGeneration"
          @click="openCreateModal"
        >
          创建 API 密钥
        </Button>
      </div>
    </div>

    <FilterToolbar v-if="apiKeys.length > 0 || searchKeyword || statusFilter !== 'all'" gap="tight">
      <Input
        :model-value="searchKeyword"
        type="text"
        placeholder="搜索密钥名称、脱敏前缀或渠道（不写入页面地址）..."
        block
        root-class="min-w-[14rem] flex-1 md:max-w-sm"
        :disabled="keysLoading || Boolean(keyBusy)"
        @update:model-value="onSearchChange"
      />
      <GroupedSelectMenu
        :model-value="statusFilter"
        :options="statusFilterOptions"
        selected-indicator="none"
        aria-label="API 密钥状态筛选"
        :disabled="keysLoading || Boolean(keyBusy)"
        @update:model-value="onStatusFilterChange"
      />
    </FilterToolbar>

    <div
      v-if="hasLoadedKeys && !hasValidKeysGeneration"
      role="alert"
      class="key-modal-callout key-modal-callout--conflict"
    >
      <Icon icon="lucide:alert-triangle" class="mt-0.5 h-4 w-4 shrink-0" />
      <div class="min-w-0 flex-1 space-y-1">
        <p class="font-semibold">当前列表缺少有效的服务端密钥域版本号，已暂时禁用写操作</p>
        <p class="text-muted-foreground">为避免并发覆盖，请点击重新加载获取最新列表与版本号后再创建、编辑、轮换或删除密钥。</p>
      </div>
      <Button size="xs" variant="outline" :disabled="keysLoading" @click="loadKeys()">
        重新加载
      </Button>
    </div>

    <PageLoadingState
      v-if="keysLoading && !hasLoadedKeys"
      compact
      dashed
      title="正在加载 API 密钥"
      description="读取密钥前缀、渠道授权范围、单密钥 IP 名单与调用统计。"
    />
    <StateBlock
      v-else-if="!hasLoadedKeys && keysLoadError"
      compact
      dashed
      title="API 密钥加载失败"
      :description="keysLoadError"
    >
      <Button size="sm" variant="outline" root-class="mt-4" @click="loadKeys()">
        重新加载
      </Button>
    </StateBlock>
    <StateBlock
      v-else-if="filteredKeys.length === 0"
      compact
      dashed
      :title="apiKeys.length === 0 ? '暂无 API 密钥' : '没有匹配的 API 密钥'"
      :description="apiKeys.length === 0 ? '点击右上角「创建 API 密钥」签发第一把外部程序调用凭据。' : '请调整搜索关键词或状态筛选条件。'"
    />
    <div v-else class="space-y-2.5">
      <div
        v-for="item in pagedKeys"
        :key="item.id"
        class="settings-list-row settings-list-row--lg flex-col gap-3 lg:flex-row lg:items-center lg:justify-between"
      >
        <div class="min-w-0 flex-1 space-y-1.5">
          <div class="flex flex-wrap items-center gap-2">
            <p class="truncate text-sm font-semibold text-foreground">{{ item.name || '未命名密钥' }}</p>
            <code
              v-if="item.key_prefix"
              class="rounded-sm border border-border bg-muted/40 px-2 py-0.5 font-mono text-xs text-foreground"
              title="密钥脱敏前缀（完整密钥不可回显）"
            >
              {{ item.key_prefix }}
            </code>
            <span
              class="rounded-sm px-2 py-0.5 text-xs font-medium"
              :class="item.enabled ? 'settings-badge-ok' : 'settings-badge-muted'"
            >
              {{ item.enabled ? '已启用' : '已停用' }}
            </span>

            <!-- 授权渠道范围：区分 null（全部保留渠道）、[]（0 个可用渠道受限）与指定数组 -->
            <span
              v-if="item.allowed_channels === null || item.allowed_channels === undefined"
              class="rounded-sm px-2 py-0.5 text-xs settings-badge-muted"
            >
              全部保留渠道
            </span>
            <span
              v-else-if="item.allowed_channels.length === 0"
              class="rounded-sm border border-amber-500/50 bg-amber-500/10 px-2 py-0.5 text-xs font-semibold text-amber-700 dark:text-amber-300"
              title="当前密钥授权渠道集合已被清理为空，无法调用任何渠道，请编辑重新勾选渠道"
            >
              0 个可用渠道（受限）
            </span>
            <template v-else>
              <ChannelBadge
                v-for="cid in item.allowed_channels"
                :key="cid"
                :channel="cid"
                size="xs"
                force
              />
            </template>

            <!-- ChatGPT 线路权限徽标：不限线路时不冗余展示，限定仅 Web / 仅 Codex 时清晰呈现 -->
            <span
              v-if="routeBadgeForKey(item)"
              class="key-route-badge"
              :class="`key-route-badge--${routeBadgeForKey(item)?.mode}`"
              :title="routeBadgeForKey(item)?.title"
            >
              {{ routeBadgeForKey(item)?.label }}
            </span>

            <!-- 单密钥 IP/CIDR 名单徽标 -->
            <span
              v-if="(item.ip_allow?.length ?? 0) > 0"
              class="key-ip-badge key-ip-badge--allow"
              :title="`单密钥允许名单（${item.ip_allow!.length} 条）：\n${item.ip_allow!.join('\n')}`"
            >
              IP 允许 {{ item.ip_allow!.length }}
            </span>
            <span
              v-if="(item.ip_deny?.length ?? 0) > 0"
              class="key-ip-badge key-ip-badge--deny"
              :title="`单密钥拒绝名单（${item.ip_deny!.length} 条）：\n${item.ip_deny!.join('\n')}`"
            >
              IP 拒绝 {{ item.ip_deny!.length }}
            </span>
          </div>

          <div class="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
            <span class="tabular-nums">
              调用统计：总计 <strong class="font-mono text-foreground">{{ item.usage_summary?.total_calls ?? 0 }}</strong>
              · 成功 <strong class="font-mono text-emerald-600">{{ item.usage_summary?.success_calls ?? 0 }}</strong>
              · 失败 <strong class="font-mono text-rose-600">{{ item.usage_summary?.failed_calls ?? 0 }}</strong>
            </span>
            <span>创建于 {{ formatDateTime(item.created_at) }}</span>
            <span v-if="item.rotated_at">轮换于 {{ formatDateTime(item.rotated_at) }}</span>
            <span v-if="item.last_used_at">
              最近调用 {{ formatDateTime(item.last_used_at) }}
            </span>
          </div>
        </div>

        <div class="flex flex-wrap items-center gap-2 shrink-0">
          <Button
            size="xs"
            variant="outline"
            :disabled="Boolean(keyBusy) || !hasValidKeysGeneration"
            @click="openEditModal(item)"
          >
            编辑
          </Button>
          <Button
            size="xs"
            variant="outline"
            :disabled="Boolean(keyBusy) || !hasValidKeysGeneration"
            @click="rotateKey(item)"
          >
            {{ keyBusy === `rotate:${item.id}` ? '轮换中...' : '轮换密钥' }}
          </Button>
          <Button
            size="xs"
            variant="outline"
            :disabled="Boolean(keyBusy) || !hasValidKeysGeneration"
            @click="toggleKeyEnabled(item)"
          >
            {{ item.enabled ? '停用' : '启用' }}
          </Button>
          <Button
            size="xs"
            variant="outline"
            root-class="text-rose-600"
            :disabled="Boolean(keyBusy) || !hasValidKeysGeneration"
            @click="deleteKey(item)"
          >
            删除
          </Button>
        </div>
      </div>

      <ListPagination
        v-if="filteredKeys.length > 0"
        :page="currentPage"
        :page-size="pageSize"
        :total-count="filteredKeys.length"
        :page-size-options="pageSizeOptions"
        unit="个密钥"
        :disabled="keysLoading || Boolean(keyBusy)"
        @update:page="onPageChange"
        @update:page-size="onPageSizeChange"
      />
    </div>
  </PagePanel>

  <!-- 创建 API 密钥弹窗 -->
  <ModalShell
    :open="keyModal === 'create'"
    max-width="40rem"
    :z-index="130"
    :close-on-backdrop="!isModalSubmitting"
    @close="requestCloseFormModal"
  >
    <ModalHeader
      title="创建 API 密钥"
      subtitle="为外部应用或脚本创建独立 Bearer 密钥；创建成功后完整明文仅展示一次。"
      :close-disabled="isModalSubmitting"
      :bordered="false"
      @close="requestCloseFormModal"
    />
    <ModalBody class="space-y-3 max-h-[70vh] overflow-y-auto">
      <div
        v-if="modalConflict"
        role="alert"
        class="key-modal-callout key-modal-callout--conflict"
      >
        <Icon icon="lucide:alert-triangle" class="mt-0.5 h-4 w-4 shrink-0" />
        <div class="min-w-0 flex-1 space-y-2">
          <p class="font-semibold">检测到密钥列表并发版本冲突，已保留当前表单草稿</p>
          <p>{{ modalConflict.message }}</p>
          <p v-if="modalConflict.loadingLatest" class="text-muted-foreground">正在拉取最新密钥域版本...</p>
          <p v-else-if="modalConflict.latestLoadError" class="text-rose-700 dark:text-rose-300">
            拉取最新状态失败：{{ modalConflict.latestLoadError }}
          </p>
          <p v-else class="text-muted-foreground">
            最新密钥域版本：<strong class="font-mono text-foreground">v{{ formatGeneration(modalConflict.latestGeneration) }}</strong>（当前表单冻结版本 v{{ formatGeneration(draftGeneration) }}）
          </p>
          <div class="flex flex-wrap gap-2">
            <Button
              v-if="modalConflict.latestLoadError"
              size="xs"
              variant="outline"
              :disabled="isModalSubmitting || modalConflict.loadingLatest"
              @click="handleModalConflict(null)"
            >
              重新拉取最新状态
            </Button>
            <Button size="xs" variant="outline" :disabled="isModalSubmitting" @click="forceCloseFormModal">
              放弃草稿并关闭
            </Button>
            <Button
              size="xs"
              variant="primary"
              :disabled="isModalSubmitting || modalConflict.loadingLatest || !isValidGeneration(modalConflict.latestGeneration) || hasIpValidationErrors || !keyForm.name.trim() || channelScopeEmpty"
              @click="resubmitModalWithLatestGeneration"
            >
              基于最新版本重新提交
            </Button>
          </div>
        </div>
      </div>

      <div
        v-if="modalError"
        role="alert"
        class="key-modal-callout key-modal-callout--danger"
      >
        <Icon icon="lucide:circle-alert" class="mt-0.5 h-4 w-4 shrink-0" />
        <p class="min-w-0 flex-1 break-words">{{ modalError }}</p>
      </div>

      <FormField label="密钥名称（必填）">
        <Input v-model.trim="keyForm.name" block :disabled="isModalSubmitting" placeholder="例如：生产渲染服务 / 脚本调用 A" />
      </FormField>
      <FormField label="授权渠道范围">
        <ChannelMultiSelect v-model="keyForm.allowedChannels" :disabled="isModalSubmitting" />
        <p v-if="channelScopeEmpty" class="mt-1 text-xs text-rose-600">
          请至少勾选一个允许调用的渠道，或勾选「全部保留渠道」。
        </p>
      </FormField>
      <FormField v-if="showChatGptRouteField" label="ChatGPT 线路权限">
        <template #label-extra>
          <HelpTip text="仅在允许调用 ChatGPT 渠道时生效。默认不限线路，网关自动在 Web 与 Codex 账号间分流。" />
        </template>
        <GroupedSelectMenu
          :model-value="keyForm.chatgptRouteMode"
          :options="chatGptRouteOptions"
          selected-indicator="none"
          aria-label="ChatGPT 线路权限"
          block
          :disabled="isModalSubmitting"
          @update:model-value="setChatGptRouteMode"
        />
      </FormField>

      <div class="key-ip-section">
        <p class="text-xs font-semibold text-foreground">单密钥 IP / CIDR 访问控制（可选）</p>
        <p class="text-[11px] leading-4 text-muted-foreground">
          与全局访问控制叠加生效：任一层拒绝名单命中即拒绝；全局与单密钥非空允许名单须分别通过。本名单仅控制业务访问，不代替 API Key 鉴权。
        </p>
        <div class="grid gap-3 md:grid-cols-2">
          <IpListTextarea
            id="create-key-ip-allow"
            v-model="keyForm.ipAllowText"
            label="单密钥允许名单（ip_allow）"
            field-name="单密钥允许名单（ip_allow）"
            help-text="留空表示单密钥层不额外限制来源 IP。"
            empty-hint="留空表示单密钥层不限制来源。"
            :rows="4"
            :disabled="isModalSubmitting"
          />
          <IpListTextarea
            id="create-key-ip-deny"
            v-model="keyForm.ipDenyText"
            label="单密钥拒绝名单（ip_deny）"
            field-name="单密钥拒绝名单（ip_deny）"
            help-text="黑名单优先：命中任意一项即拒绝本密钥调用。"
            empty-hint="留空表示单密钥层无拒绝规则。"
            :rows="4"
            :disabled="isModalSubmitting"
          />
        </div>
      </div>
    </ModalBody>
    <ModalFooter :bordered="false">
      <Button size="sm" variant="outline" :disabled="isModalSubmitting" @click="requestCloseFormModal">取消</Button>
      <Button
        size="sm"
        variant="primary"
        :disabled="isModalSubmitting || Boolean(modalConflict) || !isValidGeneration(draftGeneration) || !keyForm.name.trim() || channelScopeEmpty || hasIpValidationErrors"
        @click="submitCreateKey()"
      >
        {{ keyBusy === 'create' ? '签发中...' : '确认创建' }}
      </Button>
    </ModalFooter>
  </ModalShell>

  <!-- 编辑 API 密钥弹窗 -->
  <ModalShell
    :open="keyModal === 'edit'"
    max-width="40rem"
    :z-index="130"
    :close-on-backdrop="!isModalSubmitting"
    @close="requestCloseFormModal"
  >
    <ModalHeader
      title="编辑 API 密钥"
      subtitle="修改备注名称、授权渠道范围与单密钥 IP/CIDR 名单（仅提交实际改动字段）；如需更换密钥值请使用「轮换密钥」。"
      :close-disabled="isModalSubmitting"
      :bordered="false"
      @close="requestCloseFormModal"
    />
    <ModalBody class="space-y-3 max-h-[70vh] overflow-y-auto">
      <div
        v-if="modalConflict"
        role="alert"
        class="key-modal-callout key-modal-callout--conflict"
      >
        <Icon icon="lucide:alert-triangle" class="mt-0.5 h-4 w-4 shrink-0" />
        <div class="min-w-0 flex-1 space-y-2">
          <p class="font-semibold">检测到密钥列表并发版本冲突，已保留当前表单草稿</p>
          <p>{{ modalConflict.message }}</p>
          <p v-if="modalConflict.loadingLatest" class="text-muted-foreground">正在拉取最新密钥状态...</p>
          <p v-else-if="modalConflict.latestLoadError" class="text-rose-700 dark:text-rose-300">
            拉取最新状态失败：{{ modalConflict.latestLoadError }}
          </p>
          <div v-else-if="!modalConflict.latestItem" class="text-rose-700 dark:text-rose-300">
            该密钥已被其他会话删除，无法继续保存当前修改。
          </div>
          <div v-else class="rounded-sm border border-border bg-card p-2 text-[11px] leading-4 space-y-1">
            <p class="font-semibold text-foreground">
              最新服务端状态（v{{ formatGeneration(modalConflict.latestGeneration) }} · 表单冻结于 v{{ formatGeneration(draftGeneration) }}）
            </p>
            <p class="text-muted-foreground">
              名称：{{ modalConflict.latestItem.name }} · 状态：{{ modalConflict.latestItem.enabled ? '已启用' : '已停用' }}
              · IP 允许 {{ modalConflict.latestItem.ip_allow?.length ?? 0 }} 条
              · IP 拒绝 {{ modalConflict.latestItem.ip_deny?.length ?? 0 }} 条
            </p>
          </div>
          <div class="flex flex-wrap gap-2">
            <Button
              v-if="modalConflict.latestLoadError"
              size="xs"
              variant="outline"
              :disabled="isModalSubmitting || modalConflict.loadingLatest"
              @click="handleModalConflict(editingKey?.id ?? null)"
            >
              重新拉取最新状态
            </Button>
            <Button
              v-if="modalConflict.latestItem"
              size="xs"
              variant="outline"
              :disabled="isModalSubmitting || modalConflict.loadingLatest"
              @click="reloadEditModalFromLatest"
            >
              放弃草稿并加载最新配置
            </Button>
            <Button
              v-else
              size="xs"
              variant="outline"
              :disabled="isModalSubmitting"
              @click="forceCloseFormModal"
            >
              放弃草稿并关闭
            </Button>
            <Button
              v-if="modalConflict.latestItem"
              size="xs"
              variant="primary"
              :disabled="isModalSubmitting || modalConflict.loadingLatest || !isValidGeneration(modalConflict.latestGeneration) || hasIpValidationErrors || !keyForm.name.trim() || channelScopeEmpty"
              @click="resubmitModalWithLatestGeneration"
            >
              基于最新版本再次核对提交
            </Button>
          </div>
        </div>
      </div>

      <div
        v-if="modalError"
        role="alert"
        class="key-modal-callout key-modal-callout--danger"
      >
        <Icon icon="lucide:circle-alert" class="mt-0.5 h-4 w-4 shrink-0" />
        <p class="min-w-0 flex-1 break-words">{{ modalError }}</p>
      </div>

      <FormField label="密钥名称">
        <Input v-model.trim="keyForm.name" block :disabled="isModalSubmitting" placeholder="例如：生产渲染服务" />
      </FormField>
      <FormField label="授权渠道范围">
        <ChannelMultiSelect v-model="keyForm.allowedChannels" :disabled="isModalSubmitting" />
        <p v-if="channelScopeEmpty" class="mt-1 text-xs text-rose-600">
          请至少勾选一个允许调用的渠道，或选择「全部保留渠道」；如需暂停该密钥请直接停用
        </p>
      </FormField>
      <FormField v-if="showChatGptRouteField" label="ChatGPT 线路权限">
        <template #label-extra>
          <HelpTip text="控制该密钥调用 ChatGPT 生图模型时允许使用的线路：自动分流（Web + Codex）、仅 ChatGPT 网页（Web）或仅 Codex。" />
        </template>
        <GroupedSelectMenu
          :model-value="keyForm.chatgptRouteMode"
          :options="chatGptRouteOptions"
          selected-indicator="none"
          aria-label="ChatGPT 线路权限"
          block
          :disabled="isModalSubmitting"
          @update:model-value="setChatGptRouteMode"
        />
      </FormField>

      <div class="key-ip-section">
        <p class="text-xs font-semibold text-foreground">单密钥 IP / CIDR 访问控制</p>
        <p class="text-[11px] leading-4 text-muted-foreground">
          未改动的名单字段将保持服务端原值；清空整框并保存会显式清空该名单，且不会影响原有渠道与线路授权。
        </p>
        <div class="grid gap-3 md:grid-cols-2">
          <IpListTextarea
            id="edit-key-ip-allow"
            v-model="keyForm.ipAllowText"
            label="单密钥允许名单（ip_allow）"
            field-name="单密钥允许名单（ip_allow）"
            help-text="整框留空后保存将显式清空单密钥允许名单。"
            empty-hint="留空表示单密钥层不限制来源。"
            :rows="4"
            :disabled="isModalSubmitting"
          />
          <IpListTextarea
            id="edit-key-ip-deny"
            v-model="keyForm.ipDenyText"
            label="单密钥拒绝名单（ip_deny）"
            field-name="单密钥拒绝名单（ip_deny）"
            help-text="整框留空后保存将显式清空单密钥拒绝名单。"
            empty-hint="留空表示单密钥层无拒绝规则。"
            :rows="4"
            :disabled="isModalSubmitting"
          />
        </div>
      </div>
    </ModalBody>
    <ModalFooter :bordered="false">
      <Button size="sm" variant="outline" :disabled="isModalSubmitting" @click="requestCloseFormModal">取消</Button>
      <Button
        size="sm"
        variant="primary"
        :disabled="isModalSubmitting || Boolean(modalConflict) || !isValidGeneration(draftGeneration) || !keyForm.name.trim() || channelScopeEmpty || hasIpValidationErrors"
        @click="submitUpdateKey()"
      >
        {{ isModalSubmitting ? '保存中...' : '保存修改' }}
      </Button>
    </ModalFooter>
  </ModalShell>

  <!-- 一次性展示明文密钥弹窗（创建 / 轮换共用，禁止点遮罩误关） -->
  <ModalShell
    :open="Boolean(revealedSecret)"
    max-width="36rem"
    :z-index="145"
    :close-on-backdrop="false"
    @close="closeRevealedSecretModal"
  >
    <ModalHeader
      :title="revealedSecretTitle"
      subtitle="请立即复制并妥善保存此密钥。服务端仅持久化哈希与前缀，关闭弹窗后将无法再次查看完整明文。"
      :bordered="false"
      @close="closeRevealedSecretModal"
    />
    <ModalBody class="space-y-3">
      <div class="rounded-sm border-2 border-[var(--bauhaus-ink)] bg-muted/30 p-3">
        <p class="text-xs font-medium text-muted-foreground">完整 API 密钥（仅本次可见）</p>
        <div class="mt-1.5 flex items-start gap-2">
          <ValueSurface
            tag="p"
            mono
            break-mode="all"
            root-class="min-w-0 flex-1 select-all"
          >
            {{ revealedSecret }}
          </ValueSurface>
          <Button
            size="sm"
            variant="primary"
            root-class="shrink-0"
            @click="copySecret(revealedSecret)"
          >
            复制密钥
          </Button>
        </div>
      </div>

      <div class="rounded-sm border border-amber-500/45 bg-amber-500/10 px-3 py-2.5 text-xs leading-5 text-foreground">
        安全提示：关闭本窗口后，控制台任何页面均不会再次回显该密钥明文；如遗失请直接对该条目执行「轮换密钥」。
      </div>
    </ModalBody>
    <ModalFooter :bordered="false">
      <Button size="sm" variant="primary" @click="closeRevealedSecretModal">
        我已复制保存，关闭窗口
      </Button>
    </ModalFooter>
  </ModalShell>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { Icon } from '@iconify/vue'
import { Button, FormField, HelpTip, Input, ValueSurface } from 'nanocat-ui'
import type { ApiClientError } from '@/api/client'
import {
  keysApi,
  type ApiKeyAllowedRoute,
  type ApiKeyCreatePayload,
  type ApiKeyItem,
  type ApiKeyUpdatePayload,
} from '@/api/keys'
import ChannelBadge from '@/components/ai/ChannelBadge.vue'
import ChannelMultiSelect from '@/components/ai/ChannelMultiSelect.vue'
import FilterToolbar from '@/components/ai/FilterToolbar.vue'
import IpListTextarea from '@/components/ai/IpListTextarea.vue'
import ListPagination from '@/components/ai/ListPagination.vue'
import ModalBody from '@/components/ai/ModalBody.vue'
import ModalFooter from '@/components/ai/ModalFooter.vue'
import ModalHeader from '@/components/ai/ModalHeader.vue'
import ModalShell from '@/components/ai/ModalShell.vue'
import PageLoadingState from '@/components/ai/PageLoadingState.vue'
import PagePanel from '@/components/ai/PagePanel.vue'
import StateBlock from '@/components/ai/StateBlock.vue'
import GroupedSelectMenu from '@/components/ui/GroupedSelectMenu.vue'
import { useClipboard } from '@/composables/useClipboard'
import { useConfirmDialog } from '@/composables/useConfirmDialog'
import {
  createLatestRequestGuard,
  isRequestCanceledError,
  useListRouteState,
} from '@/composables/useListRouteState'
import { useToast } from '@/composables/useToast'
import { useUnsavedGuard } from '@/composables/useUnsavedGuard'
import {
  areIpListsEqual,
  formatIpListToText,
  isValidGeneration,
  normalizeIpTextareaForCompare,
  parseAndValidateIpListText,
} from '@/lib/ipPolicyValidation'
import { preferenceKeys } from '@/lib/preferences'
import type { KeysStatusFilter } from '@/router/query'

type ChatGptRouteMode = 'auto' | 'web' | 'codex'

interface KeyFormSnapshot {
  name: string
  allowedChannels: string[] | null
  allowedRoutes: ApiKeyAllowedRoute[]
  chatgptRouteMode: ChatGptRouteMode
  ipAllow: string[]
  ipDeny: string[]
  ipAllowTextNorm: string
  ipDenyTextNorm: string
}

interface KeyModalConflict {
  message: string
  loadingLatest: boolean
  latestGeneration: number | null
  latestItem: ApiKeyItem | null
  latestLoadError: string
}

const route = useRoute()
const router = useRouter()
const toast = useToast()
const { copy } = useClipboard()
const confirmDialog = useConfirmDialog()
const readGuard = createLatestRequestGuard()

const apiKeys = ref<ApiKeyItem[]>([])
const keysGeneration = ref<number | null>(null)
const hasLoadedKeys = ref(false)
const keysLoading = ref(false)
const keysLoadError = ref('')
const keyBusy = ref('')

const keyModal = ref<'create' | 'edit' | ''>('')
const editingKey = ref<ApiKeyItem | null>(null)
const draftGeneration = ref<number | null>(null)
const initialDraftSnapshot = ref<KeyFormSnapshot | null>(null)
const modalError = ref('')
const modalConflict = ref<KeyModalConflict | null>(null)

// 明文密钥仅驻留当前弹窗内存，绝不写入 URL / history.state / storage
const revealedSecret = ref('')
const revealedSecretTitle = ref('API 密钥已创建')
// 生命周期代次：卸载或强制会话清理时递增，阻断在途写响应晚到后误写 revealedSecret 或弹 toast
let lifecycleEpoch = 0

// 页内自由搜索（不写入 URL；浏览器前进/后退回放时自动复位为空）
const searchKeyword = ref('')

const listRoute = useListRouteState({
  policy: 'keys',
  route,
  router,
  preferenceKey: preferenceKeys.keysPageSize,
  onChange: (_nextState, meta) => {
    if (meta.source === 'pop') {
      searchKeyword.value = ''
    }
    if (hasLoadedKeys.value) {
      void reconcileFilteredPage()
    }
  },
})

const statusFilter = computed<KeysStatusFilter>(() => listRoute.state.value.status)
const currentPage = computed(() => listRoute.state.value.page)
const pageSize = computed(() => listRoute.state.value.pageSize)
const pageSizeOptions = computed(() => [...listRoute.pageSizeOptions])

const statusFilterOptions = [
  { label: '全部状态', value: 'all' },
  { label: '仅已启用', value: 'enabled' },
  { label: '仅已停用', value: 'disabled' },
] as const

const chatGptRouteOptions = [
  { label: '自动分流（Web + Codex）', value: 'auto' },
  { label: '仅 ChatGPT 网页（Web）', value: 'web' },
  { label: '仅 Codex', value: 'codex' },
] as const

const keyForm = ref<{
  name: string
  allowedChannels: string[] | null
  chatgptRouteMode: ChatGptRouteMode
  ipAllowText: string
  ipDenyText: string
}>({
  name: '',
  allowedChannels: null,
  chatgptRouteMode: 'auto',
  ipAllowText: '',
  ipDenyText: '',
})

const hasValidKeysGeneration = computed(() => isValidGeneration(keysGeneration.value))

const ipAllowValidation = computed(() =>
  parseAndValidateIpListText(keyForm.value.ipAllowText, '单密钥允许名单（ip_allow）'),
)
const ipDenyValidation = computed(() =>
  parseAndValidateIpListText(keyForm.value.ipDenyText, '单密钥拒绝名单（ip_deny）'),
)
const hasIpValidationErrors = computed(() => (
  !ipAllowValidation.value.valid || !ipDenyValidation.value.valid
))

const isModalSubmitting = computed(() => (
  keyBusy.value === 'create'
  || Boolean(editingKey.value && keyBusy.value === `edit:${editingKey.value.id}`)
))

function includesChatGptChannel(allowedChannels: string[] | null | undefined): boolean {
  if (allowedChannels === null || allowedChannels === undefined) return true
  return allowedChannels.some((cid) => String(cid || '').trim().toLowerCase() === 'chatgpt')
}

function normalizeRouteList(routes: ApiKeyAllowedRoute[] | null | undefined): ApiKeyAllowedRoute[] {
  if (!Array.isArray(routes)) return []
  const out: ApiKeyAllowedRoute[] = []
  for (const item of routes) {
    const clean = String(item || '').trim().toLowerCase()
    if ((clean === 'web' || clean === 'codex') && !out.includes(clean)) {
      out.push(clean)
    }
  }
  return out
}

function routeModeFromAllowedRoutes(routes: ApiKeyAllowedRoute[] | null | undefined): ChatGptRouteMode {
  const normalized = normalizeRouteList(routes)
  if (normalized.length === 1 && normalized[0] === 'web') return 'web'
  if (normalized.length === 1 && normalized[0] === 'codex') return 'codex'
  return 'auto'
}

function allowedRoutesFromMode(mode: ChatGptRouteMode): ApiKeyAllowedRoute[] {
  if (mode === 'web') return ['web']
  if (mode === 'codex') return ['codex']
  return []
}

function setChatGptRouteMode(value: string | number) {
  const raw = String(value || '').trim().toLowerCase()
  keyForm.value.chatgptRouteMode = raw === 'web' || raw === 'codex' ? raw : 'auto'
}

function routeBadgeForKey(item: ApiKeyItem): { mode: 'web' | 'codex'; label: string; title: string } | null {
  if (!includesChatGptChannel(item.allowed_channels)) return null
  const mode = routeModeFromAllowedRoutes(item.allowed_routes)
  if (mode === 'web') {
    return {
      mode: 'web',
      label: '仅 Web',
      title: 'ChatGPT 线路权限：仅允许使用 ChatGPT 网页（Web）线路',
    }
  }
  if (mode === 'codex') {
    return {
      mode: 'codex',
      label: '仅 Codex',
      title: 'ChatGPT 线路权限：仅允许使用 Codex 线路',
    }
  }
  return null
}

function sameChannels(a: string[] | null | undefined, b: string[] | null | undefined): boolean {
  // 严格区分 null（全部保留渠道）与 []（0 个可用渠道受限态）
  if (a === null && b === null) return true
  if (a === null || b === null) return false
  if (a === undefined && b === undefined) return true
  if (a === undefined || b === undefined) return false
  const left = [...a].sort()
  const right = [...b].sort()
  if (left.length !== right.length) return false
  return left.every((value, index) => value === right[index])
}

function sameRoutes(a: ApiKeyAllowedRoute[] | null | undefined, b: ApiKeyAllowedRoute[] | null | undefined): boolean {
  return routeModeFromAllowedRoutes(a) === routeModeFromAllowedRoutes(b)
}

const showChatGptRouteField = computed(() => includesChatGptChannel(keyForm.value.allowedChannels))

const channelScopeEmpty = computed(() => {
  const value = keyForm.value.allowedChannels
  return value !== null && value.length === 0
})

const hasUnsavedKeyDraft = computed(() => {
  if (!keyModal.value || !initialDraftSnapshot.value) return false
  if (modalConflict.value) return true
  const snap = initialDraftSnapshot.value
  return (
    keyForm.value.name.trim() !== snap.name
    || !sameChannels(keyForm.value.allowedChannels, snap.allowedChannels)
    || keyForm.value.chatgptRouteMode !== snap.chatgptRouteMode
    || normalizeIpTextareaForCompare(keyForm.value.ipAllowText) !== snap.ipAllowTextNorm
    || normalizeIpTextareaForCompare(keyForm.value.ipDenyText) !== snap.ipDenyTextNorm
  )
})

const filteredKeys = computed(() => {
  const kw = searchKeyword.value.trim().toLowerCase()
  return apiKeys.value.filter((item) => {
    if (statusFilter.value === 'enabled' && !item.enabled) return false
    if (statusFilter.value === 'disabled' && item.enabled) return false
    if (!kw) return true
    const channelsText = item.allowed_channels == null ? '全部保留渠道 all' : item.allowed_channels.join(' ')
    const routeBadge = routeBadgeForKey(item)
    const routesText = includesChatGptChannel(item.allowed_channels)
      ? (routeBadge ? `${routeBadge.mode} ${routeBadge.label}` : '自动分流 web codex')
      : ''
    const ipText = [...(item.ip_allow || []), ...(item.ip_deny || [])].join(' ')
    return [item.name, item.key_prefix, item.id, channelsText, routesText, ipText]
      .some((val) => String(val || '').toLowerCase().includes(kw))
  })
})

const pagedKeys = computed(() => {
  const totalPages = Math.max(1, Math.ceil(filteredKeys.value.length / Math.max(1, pageSize.value)))
  const safePage = Math.min(Math.max(1, currentPage.value), totalPages)
  const start = (safePage - 1) * pageSize.value
  return filteredKeys.value.slice(start, start + pageSize.value)
})

let runInternalRouteReplace: <T>(action: () => Promise<T> | T) => Promise<T> = async (action) => await action()

async function reconcileFilteredPage() {
  if (!hasLoadedKeys.value) return
  // 内部页码回正（删光末页、409 冲突刷新缩页、创建/轮换后重算页数）经内部导航旁路，
  // 绝不误触未保存更改弹窗或误清 409 草稿与一次性明文密钥。
  await runInternalRouteReplace(() => listRoute.reconcileTotal(filteredKeys.value.length))
}

function onSearchChange(value: string) {
  searchKeyword.value = value
  if (currentPage.value > 1) {
    void listRoute.setPage(1)
  }
}

function onStatusFilterChange(value: string | number) {
  const raw = String(value || '').trim().toLowerCase()
  const next: KeysStatusFilter = raw === 'enabled' || raw === 'disabled' ? raw : 'all'
  void listRoute.setFilters({ status: next })
}

function onPageChange(nextPage: number) {
  void listRoute.setPage(nextPage)
}

function onPageSizeChange(nextSize: number) {
  void listRoute.setPageSize(nextSize)
}

function formatGeneration(value: number | null | undefined): string {
  return isValidGeneration(value) ? String(value) : '未知'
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

function formatSafeKeyError(error: unknown, fallback: string): string {
  const err = error as (ApiClientError & { code?: string }) | null
  if (!err) return fallback
  if (err.code === 'ECONNABORTED' || /timeout/i.test(String(err.message || ''))) {
    return '请求超时，未能确认写入结果且未自动重试；请先刷新列表核对最新状态。'
  }
  if (err.status === 503) {
    return err.message || '密钥存储服务暂不可用，本次未写入任何更改，请稍后重试。'
  }
  return err.message || fallback
}

async function copySecret(value: string) {
  if (!value) return
  await copy(value, {
    success: '完整 API 密钥已复制到剪贴板',
    error: '复制失败，请手动选中复制',
  })
}

function closeRevealedSecretModal() {
  revealedSecret.value = ''
  revealedSecretTitle.value = 'API 密钥已创建'
}

function resetForm() {
  keyForm.value = {
    name: '',
    allowedChannels: null,
    chatgptRouteMode: 'auto',
    ipAllowText: '',
    ipDenyText: '',
  }
  editingKey.value = null
  draftGeneration.value = null
  initialDraftSnapshot.value = null
  modalError.value = ''
  modalConflict.value = null
}

function forceCloseFormModal() {
  keyModal.value = ''
  resetForm()
}

function buildSnapshotFromItem(item: ApiKeyItem): KeyFormSnapshot {
  const ipAllow = Array.isArray(item.ip_allow) ? [...item.ip_allow] : []
  const ipDeny = Array.isArray(item.ip_deny) ? [...item.ip_deny] : []
  const allowedChannels = item.allowed_channels === null || item.allowed_channels === undefined
    ? null
    : [...item.allowed_channels]
  const allowedRoutes = normalizeRouteList(item.allowed_routes)
  return {
    name: (item.name || '').trim(),
    allowedChannels,
    allowedRoutes,
    chatgptRouteMode: routeModeFromAllowedRoutes(allowedRoutes),
    ipAllow,
    ipDeny,
    ipAllowTextNorm: formatIpListToText(ipAllow),
    ipDenyTextNorm: formatIpListToText(ipDeny),
  }
}

function openCreateModal() {
  if (!hasValidKeysGeneration.value) return
  resetForm()
  // 打开时冻结当前密钥域版本（含 0），后台列表刷新绝不替换打开中弹窗的 draftGeneration
  draftGeneration.value = keysGeneration.value
  initialDraftSnapshot.value = {
    name: '',
    allowedChannels: null,
    allowedRoutes: [],
    chatgptRouteMode: 'auto',
    ipAllow: [],
    ipDeny: [],
    ipAllowTextNorm: '',
    ipDenyTextNorm: '',
  }
  keyModal.value = 'create'
}

function openEditModal(item: ApiKeyItem) {
  if (!hasValidKeysGeneration.value) return
  resetForm()
  const snap = buildSnapshotFromItem(item)
  editingKey.value = item
  draftGeneration.value = keysGeneration.value
  initialDraftSnapshot.value = snap
  keyForm.value = {
    name: item.name || '',
    allowedChannels: snap.allowedChannels === null ? null : [...snap.allowedChannels],
    chatgptRouteMode: snap.chatgptRouteMode,
    ipAllowText: snap.ipAllowTextNorm,
    ipDenyText: snap.ipDenyTextNorm,
  }
  keyModal.value = 'edit'
}

async function requestCloseFormModal() {
  if (isModalSubmitting.value) return
  if (hasUnsavedKeyDraft.value) {
    const confirmed = await confirmDialog.ask({
      title: '放弃未保存的密钥草稿？',
      message: '关闭弹窗将丢弃当前未保存的密钥表单内容，是否继续？',
      confirmText: '放弃并关闭',
      cancelText: '继续编辑',
    })
    if (!confirmed) return
  }
  forceCloseFormModal()
}

function applyMutationListState(items: ApiKeyItem[] | undefined, generation: number | undefined, currentGen: number | undefined) {
  if (Array.isArray(items)) {
    apiKeys.value = items
    hasLoadedKeys.value = true
  }
  const nextGen = isValidGeneration(generation)
    ? generation
    : (isValidGeneration(currentGen) ? currentGen : null)
  if (nextGen !== null) {
    keysGeneration.value = nextGen
  }
}

async function loadKeys(options?: { silent?: boolean }): Promise<boolean> {
  const req = readGuard.begin()
  keysLoading.value = true
  if (!options?.silent) {
    keysLoadError.value = ''
  }
  try {
    const response = await keysApi.list({ signal: req.signal })
    if (!req.isCurrent()) return false
    apiKeys.value = Array.isArray(response.items) ? response.items : []
    keysGeneration.value = isValidGeneration(response.generation) ? response.generation : null
    hasLoadedKeys.value = true
    keysLoadError.value = ''
    await reconcileFilteredPage()
    return true
  } catch (error: unknown) {
    if (isRequestCanceledError(error) || !req.isCurrent()) return false
    const msg = formatSafeKeyError(error, '加载 API 密钥列表失败')
    if (!hasLoadedKeys.value) {
      keysLoadError.value = msg
    }
    if (!options?.silent) {
      toast.error(msg)
    }
    return false
  } finally {
    if (req.isCurrent()) {
      keysLoading.value = false
    }
  }
}

async function handleModalConflict(targetKeyId: string | null) {
  modalError.value = ''
  modalConflict.value = {
    message: '在您编辑期间密钥列表已被其他会话或窗口更新（版本冲突），当前表单内容已保留。请核对最新状态后选择放弃草稿或基于最新版本重新提交。',
    loadingLatest: true,
    latestGeneration: null,
    latestItem: null,
    latestLoadError: '',
  }
  toast.warning('密钥配置发生并发版本冲突，已保留当前草稿')

  const ok = await loadKeys({ silent: true })
  if (!modalConflict.value) return
  if (!ok) {
    modalConflict.value = {
      ...modalConflict.value,
      loadingLatest: false,
      latestLoadError: '无法获取最新密钥列表，请稍后重试。',
    }
    return
  }
  const latestItem = targetKeyId
    ? (apiKeys.value.find((entry) => entry.id === targetKeyId) ?? null)
    : null
  modalConflict.value = {
    ...modalConflict.value,
    loadingLatest: false,
    latestGeneration: keysGeneration.value,
    latestItem,
    latestLoadError: '',
  }
}

function reloadEditModalFromLatest() {
  const latest = modalConflict.value?.latestItem
  const latestGen = modalConflict.value?.latestGeneration
  if (!latest || !isValidGeneration(latestGen) || isModalSubmitting.value) return
  const snap = buildSnapshotFromItem(latest)
  editingKey.value = latest
  draftGeneration.value = latestGen
  initialDraftSnapshot.value = snap
  keyForm.value = {
    name: latest.name || '',
    allowedChannels: snap.allowedChannels === null ? null : [...snap.allowedChannels],
    chatgptRouteMode: snap.chatgptRouteMode,
    ipAllowText: snap.ipAllowTextNorm,
    ipDenyText: snap.ipDenyTextNorm,
  }
  modalConflict.value = null
  modalError.value = ''
  toast.info('已放弃草稿并加载最新密钥配置')
}

async function resubmitModalWithLatestGeneration() {
  const conflict = modalConflict.value
  const latestGen = conflict?.latestGeneration
  if (!conflict || !isValidGeneration(latestGen) || isModalSubmitting.value) return
  if (keyModal.value === 'create') {
    await submitCreateKey({ expectedGeneration: latestGen })
  } else if (keyModal.value === 'edit') {
    if (!conflict.latestItem) return
    await submitUpdateKey({
      expectedGeneration: latestGen,
      baseSnapshot: buildSnapshotFromItem(conflict.latestItem),
    })
  }
}

async function submitCreateKey(override?: { expectedGeneration?: number }) {
  const name = keyForm.value.name.trim()
  if (!name || channelScopeEmpty.value || keyBusy.value) return
  const expectedGen = override?.expectedGeneration !== undefined
    ? override.expectedGeneration
    : draftGeneration.value
  if (!isValidGeneration(expectedGen)) {
    modalError.value = '缺少有效的密钥域版本号，请关闭弹窗并刷新列表后重试。'
    return
  }
  if (hasIpValidationErrors.value) {
    const firstErr = ipAllowValidation.value.errors[0] || ipDenyValidation.value.errors[0]
    if (firstErr) {
      modalError.value = firstErr.message
      toast.error(firstErr.message)
    }
    return
  }

  const allowedRoutes = showChatGptRouteField.value
    ? allowedRoutesFromMode(keyForm.value.chatgptRouteMode)
    : []

  const payload: ApiKeyCreatePayload = {
    name,
    allowed_channels: keyForm.value.allowedChannels,
    expected_generation: expectedGen,
    ...(allowedRoutes.length > 0 ? { allowed_routes: allowedRoutes } : {}),
    ...(ipAllowValidation.value.entries.length > 0 ? { ip_allow: ipAllowValidation.value.entries } : {}),
    ...(ipDenyValidation.value.entries.length > 0 ? { ip_deny: ipDenyValidation.value.entries } : {}),
  }

  const myLifecycle = lifecycleEpoch
  keyBusy.value = 'create'
  modalError.value = ''
  try {
    const response = await keysApi.create(payload)
    if (myLifecycle !== lifecycleEpoch) return
    draftGeneration.value = expectedGen
    modalConflict.value = null
    applyMutationListState(response.items, response.generation, response.current_generation)
    forceCloseFormModal()
    revealedSecretTitle.value = `API 密钥「${response.item?.name || name}」已创建`
    revealedSecret.value = response.key || ''
    toast.success('API 密钥已创建')
    await reconcileFilteredPage()
  } catch (error: unknown) {
    if (myLifecycle !== lifecycleEpoch) return
    const err = error as ApiClientError | null
    if (err?.status === 409 || err?.code === 'generation_conflict') {
      await handleModalConflict(null)
      return
    }
    const msg = formatSafeKeyError(error, '创建 API 密钥失败')
    modalError.value = msg
    toast.error(msg)
  } finally {
    if (myLifecycle === lifecycleEpoch) {
      keyBusy.value = ''
    }
  }
}

async function submitUpdateKey(override?: { expectedGeneration?: number; baseSnapshot?: KeyFormSnapshot }) {
  const item = editingKey.value
  const snap = override?.baseSnapshot ?? initialDraftSnapshot.value
  if (!item || !snap || keyBusy.value) return
  const nextName = keyForm.value.name.trim()
  if (!nextName || channelScopeEmpty.value) return
  const expectedGen = override?.expectedGeneration !== undefined
    ? override.expectedGeneration
    : draftGeneration.value
  if (!isValidGeneration(expectedGen)) {
    modalError.value = '缺少有效的密钥域版本号，请关闭弹窗并刷新列表后重试。'
    return
  }
  if (hasIpValidationErrors.value) {
    const firstErr = ipAllowValidation.value.errors[0] || ipDenyValidation.value.errors[0]
    if (firstErr) {
      modalError.value = firstErr.message
      toast.error(firstErr.message)
    }
    return
  }

  const nextChannels = keyForm.value.allowedChannels
  const nextRoutes = showChatGptRouteField.value
    ? allowedRoutesFromMode(keyForm.value.chatgptRouteMode)
    : []

  // 严格构造最小差量 PATCH：未变动字段省略以保持原值，显式清空 IP 名单发 []；
  // 严禁混淆 allowed_channels: null 与 []，编辑 IP 名单绝不隐式重置 allowed_routes
  const updates: ApiKeyUpdatePayload = {}
  if (nextName !== snap.name) {
    updates.name = nextName
  }
  const channelsChanged = !sameChannels(nextChannels, snap.allowedChannels)
  if (channelsChanged) {
    updates.allowed_channels = nextChannels
  }
  if (showChatGptRouteField.value) {
    if (!sameRoutes(nextRoutes, snap.allowedRoutes)) {
      updates.allowed_routes = nextRoutes
    }
  } else if (channelsChanged && snap.allowedRoutes.length > 0) {
    updates.allowed_routes = []
  }

  if (!areIpListsEqual(ipAllowValidation.value.entries, snap.ipAllow)) {
    updates.ip_allow = ipAllowValidation.value.entries
  }
  if (!areIpListsEqual(ipDenyValidation.value.entries, snap.ipDeny)) {
    updates.ip_deny = ipDenyValidation.value.entries
  }

  if (Object.keys(updates).length === 0) {
    if (override?.baseSnapshot) {
      toast.info('当前配置与服务端最新状态一致，无需重复保存')
    }
    forceCloseFormModal()
    return
  }

  updates.expected_generation = expectedGen

  const myLifecycle = lifecycleEpoch
  keyBusy.value = `edit:${item.id}`
  modalError.value = ''
  try {
    const response = await keysApi.update(item.id, updates)
    if (myLifecycle !== lifecycleEpoch) return
    draftGeneration.value = expectedGen
    modalConflict.value = null
    applyMutationListState(response.items, response.generation, response.current_generation)
    toast.success('API 密钥配置已更新')
    forceCloseFormModal()
    await reconcileFilteredPage()
  } catch (error: unknown) {
    if (myLifecycle !== lifecycleEpoch) return
    const err = error as ApiClientError | null
    if (err?.status === 409 || err?.code === 'generation_conflict') {
      await handleModalConflict(item.id)
      return
    }
    const msg = formatSafeKeyError(error, '更新 API 密钥失败')
    modalError.value = msg
    toast.error(msg)
  } finally {
    if (myLifecycle === lifecycleEpoch) {
      keyBusy.value = ''
    }
  }
}

/**
 * 启停切换：携带当前 keysGeneration 执行乐观并发控制；409 时刷新列表提示重试，不自动重放。
 */
async function toggleKeyEnabled(item: ApiKeyItem) {
  if (keyBusy.value || !isValidGeneration(keysGeneration.value)) return
  const myLifecycle = lifecycleEpoch
  const targetEnabled = !item.enabled
  const expectedGen = keysGeneration.value
  keyBusy.value = `toggle:${item.id}`
  try {
    const response = await keysApi.update(item.id, {
      enabled: targetEnabled,
      expected_generation: expectedGen,
    })
    if (myLifecycle !== lifecycleEpoch) return
    applyMutationListState(response.items, response.generation, response.current_generation)
    await reconcileFilteredPage()
    toast.success(targetEnabled ? `密钥「${item.name}」已启用` : `密钥「${item.name}」已停用`)
  } catch (error: unknown) {
    if (myLifecycle !== lifecycleEpoch) return
    const err = error as ApiClientError | null
    if (err?.status === 409 || err?.code === 'generation_conflict') {
      toast.warning('密钥列表已被其他会话更新，已自动刷新最新状态，请核对后重试')
      await loadKeys({ silent: true })
      return
    }
    toast.error(formatSafeKeyError(error, '切换 API 密钥状态失败'))
  } finally {
    if (myLifecycle === lifecycleEpoch) {
      keyBusy.value = ''
    }
  }
}

/**
 * 轮换密钥：旧凭据立即失效，保留 ID、名称、渠道授权、线路权限、IP 名单与历史用量归属，并一次性展示新明文。
 */
async function rotateKey(item: ApiKeyItem) {
  if (keyBusy.value || !isValidGeneration(keysGeneration.value)) return
  const expectedGen = keysGeneration.value
  const confirmed = await confirmDialog.ask({
    title: '轮换 API 密钥凭据',
    message: `确认轮换密钥「${item.name || item.id}」（当前前缀 ${item.key_prefix || '-'}）吗？\n\n轮换后旧密钥将立即失效，密钥 ID、渠道与线路权限、单密钥 IP 名单及历史调用统计保持不变，并生成仅展示一次的新密钥。`,
    confirmText: '确认轮换',
    cancelText: '取消',
  })
  if (!confirmed || keyBusy.value) return

  const myLifecycle = lifecycleEpoch
  keyBusy.value = `rotate:${item.id}`
  try {
    const response = await keysApi.rotate(item.id, { expected_generation: expectedGen })
    if (myLifecycle !== lifecycleEpoch) return
    applyMutationListState(response.items, response.generation, response.current_generation)
    revealedSecretTitle.value = `API 密钥「${response.item?.name || item.name}」已完成轮换`
    revealedSecret.value = response.key || ''
    toast.success('密钥已轮换，旧凭据已立即失效')
    await reconcileFilteredPage()
  } catch (error: unknown) {
    if (myLifecycle !== lifecycleEpoch) return
    const err = error as ApiClientError | null
    if (err?.status === 409 || err?.code === 'generation_conflict') {
      toast.warning('密钥列表已被其他会话更新，已自动刷新最新状态，请核对后重试')
      await loadKeys({ silent: true })
      return
    }
    toast.error(formatSafeKeyError(error, '轮换 API 密钥失败'))
  } finally {
    if (myLifecycle === lifecycleEpoch) {
      keyBusy.value = ''
    }
  }
}

async function deleteKey(item: ApiKeyItem) {
  if (keyBusy.value || !isValidGeneration(keysGeneration.value)) return
  const expectedGen = keysGeneration.value
  const confirmed = await confirmDialog.ask({
    title: '删除 API 密钥',
    message: `确定永久删除 API 密钥「${item.name || item.id}」（前缀 ${item.key_prefix || '-'}）吗？删除后使用该密钥的外部程序将立即收到 401 拒绝。`,
    confirmText: '确认删除',
    cancelText: '取消',
  })
  if (!confirmed || keyBusy.value) return

  const myLifecycle = lifecycleEpoch
  keyBusy.value = `delete:${item.id}`
  try {
    const response = await keysApi.delete(item.id, { expected_generation: expectedGen })
    if (myLifecycle !== lifecycleEpoch) return
    applyMutationListState(response.items, response.generation, response.current_generation)
    if (editingKey.value?.id === item.id) {
      forceCloseFormModal()
    }
    toast.success('API 密钥已删除')
    await reconcileFilteredPage()
  } catch (error: unknown) {
    if (myLifecycle !== lifecycleEpoch) return
    const err = error as ApiClientError | null
    if (err?.status === 409 || err?.code === 'generation_conflict') {
      toast.warning('密钥列表已被其他会话更新，已自动刷新最新状态，请核对后重试')
      await loadKeys({ silent: true })
      return
    }
    toast.error(formatSafeKeyError(error, '删除 API 密钥失败'))
  } finally {
    if (myLifecycle === lifecycleEpoch) {
      keyBusy.value = ''
    }
  }
}

function clearSensitiveState() {
  lifecycleEpoch += 1
  keyBusy.value = ''
  readGuard.cancel()
  closeRevealedSecretModal()
  forceCloseFormModal()
}

const { runInternalValidationNavigation } = useUnsavedGuard({
  guardRouteUpdate: true,
  guardQueryChange: true,
  isDirty: () => hasUnsavedKeyDraft.value || Boolean(keyBusy.value) || Boolean(revealedSecret.value),
  onDiscard: () => {
    clearSensitiveState()
  },
  onForcedCleanup: () => {
    clearSensitiveState()
    searchKeyword.value = ''
  },
  updateMessage: '当前有未保存的 API 密钥编辑、提交中操作或仅展示一次的明文弹窗。切换或回退地址将关闭弹窗并清理草稿/明文，是否继续？',
  leaveMessage: '当前有未保存的 API 密钥编辑、提交中操作或仅展示一次的明文弹窗。离开页面将丢弃草稿并清理内存明文，是否继续？',
})
runInternalRouteReplace = runInternalValidationNavigation

onMounted(() => {
  void loadKeys()
})

onBeforeUnmount(() => {
  clearSensitiveState()
})
</script>

<style scoped>
.key-route-badge,
.key-ip-badge {
  display: inline-flex;
  align-items: center;
  min-height: 1.25rem;
  padding: 0.1rem 0.45rem;
  border-radius: var(--radius);
  font-family: var(--font-display);
  font-size: 10px;
  font-weight: 700;
  letter-spacing: 0.04em;
  line-height: 1;
  white-space: nowrap;
}

.key-route-badge--web {
  border: 1px solid color-mix(in srgb, var(--bauhaus-blue, #2d5da1) 45%, transparent);
  background: color-mix(in srgb, var(--bauhaus-blue, #2d5da1) 12%, transparent);
  color: var(--bauhaus-blue, #2d5da1);
}

.key-route-badge--codex {
  border: 1px solid color-mix(in srgb, #6d4aff 45%, transparent);
  background: color-mix(in srgb, #6d4aff 13%, transparent);
  color: #5535d8;
}

.key-ip-badge--allow {
  border: 1px solid color-mix(in srgb, #059669 45%, transparent);
  background: color-mix(in srgb, #059669 11%, transparent);
  color: #047857;
}

.key-ip-badge--deny {
  border: 1px solid color-mix(in srgb, #dc2626 45%, transparent);
  background: color-mix(in srgb, #dc2626 11%, transparent);
  color: #b91c1c;
}

.key-ip-section {
  padding-top: 0.75rem;
  border-top: 1px solid hsl(var(--border));
  display: flex;
  flex-direction: column;
  gap: 0.5rem;
}

.key-modal-callout {
  display: flex;
  align-items: flex-start;
  gap: 0.6rem;
  padding: 0.7rem 0.85rem;
  border-radius: var(--radius, 2px);
  font-size: 12px;
  line-height: 1.5;
}

.key-modal-callout--conflict {
  border: 1.5px solid color-mix(in srgb, #d97706 60%, transparent);
  background: color-mix(in srgb, #f59e0b 11%, transparent);
  color: hsl(var(--foreground));
}

.key-modal-callout--danger {
  border: 1px solid color-mix(in srgb, #dc2626 48%, transparent);
  background: color-mix(in srgb, #dc2626 9%, transparent);
  color: #991b1b;
}

html[data-theme='dark'] .key-route-badge--web {
  border-color: color-mix(in srgb, #3d8fd9 55%, transparent);
  background: color-mix(in srgb, #3d8fd9 18%, transparent);
  color: #8cc4ff;
}

html[data-theme='dark'] .key-route-badge--codex {
  border-color: color-mix(in srgb, #9b82ff 55%, transparent);
  background: color-mix(in srgb, #9b82ff 18%, transparent);
  color: #c5b6ff;
}

html[data-theme='dark'] .key-ip-badge--allow {
  border-color: color-mix(in srgb, #34d399 50%, transparent);
  background: color-mix(in srgb, #059669 18%, transparent);
  color: #6ee7b7;
}

html[data-theme='dark'] .key-ip-badge--deny {
  border-color: color-mix(in srgb, #f87171 50%, transparent);
  background: color-mix(in srgb, #dc2626 18%, transparent);
  color: #fca5a5;
}

html[data-theme='dark'] .key-modal-callout--conflict {
  border-color: color-mix(in srgb, #fbbf24 55%, transparent);
  background: color-mix(in srgb, #d97706 16%, transparent);
}

html[data-theme='dark'] .key-modal-callout--danger {
  border-color: color-mix(in srgb, #f87171 50%, transparent);
  background: color-mix(in srgb, #dc2626 16%, transparent);
  color: #fca5a5;
}
</style>

<template>
  <div class="space-y-6">
    <PagePanel>
      <div class="space-y-5">
        <div class="flex flex-wrap items-start justify-between gap-3">
          <div>
            <p class="ui-section-title">系统设置</p>
            <p class="mt-1 text-xs text-muted-foreground">维护三渠道图片网关参数、出站代理、图片存储、本地备份与业务访问控制。</p>
          </div>
          <div v-if="activeSettingsTab !== 'security'" class="flex flex-wrap gap-2">
            <Button size="sm" variant="outline" :disabled="settingsStore.isLoading || isSaving" @click="handleManualReload">
              {{ settingsStore.isLoading ? '刷新中...' : '刷新' }}
            </Button>
            <Button size="sm" variant="primary" :disabled="isSaving || !localSettings" @click="handleSave">
              {{ isSaving ? '保存中...' : '保存设置' }}
            </Button>
          </div>
        </div>

        <ConsoleSegmentedTabs
          :model-value="activeSettingsTab"
          :options="settingsTabs"
          aria-label="设置分组"
          @update:model-value="handleSettingsTabChange"
        />

        <SettingsSecurityPanel
          v-if="activeSettingsTab === 'security'"
          ref="securityPanelRef"
        />

        <SettingsApiDocsPanel
          v-else-if="activeSettingsTab === 'api-docs'"
        />

        <div v-else-if="!localSettings" class="py-10 text-center text-sm text-muted-foreground">
          <PageLoadingState
            v-if="settingsStore.isLoading"
            title="正在加载设置"
            description="读取系统配置、存储配置和外部连接。"
          />
          <StateBlock
            v-else
            title="设置加载失败"
            :description="settingsLoadError || '未获取到系统配置，请重新加载。'"
          >
            <Button size="sm" variant="outline" root-class="mt-4" @click="reloadSettings(true)">
              重新加载
            </Button>
          </StateBlock>
        </div>

        <div v-else-if="activeSettingsTab === 'basic'" class="space-y-4">
          <SurfaceBox density="compact" class="flex flex-wrap items-center justify-between gap-3">
            <p class="text-xs leading-5 text-muted-foreground">
              管理台采用单管理员 Cookie 会话与 CSRF 保护；外部应用与脚本调用请前往独立的
              <RouterLink to="/keys" class="font-medium text-primary underline-offset-2 hover:underline">「API 密钥」</RouterLink>
              页面签发无角色独立密钥。
            </p>
            <Button size="xs" variant="outline" @click="openPasswordModal">
              修改管理员密码
            </Button>
          </SurfaceBox>

          <div class="grid gap-4 xl:grid-cols-3">
            <div class="space-y-4 xl:col-span-2">
              <FormSection collapsible icon="mdi:cog-outline" title="基础配置" subtitle="连接、访问与默认出站；清理与图片项在右列。">
                <div class="settings-block-stack">
                  <section class="settings-block">
                    <header class="settings-block__header">
                      <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:lan-connect" /></span>
                      <div class="settings-block__headtext">
                        <p class="settings-block__title">连接与访问</p>
                        <p class="settings-block__desc">图片访问前缀与默认出站（各渠道探活间隔在对应渠道页设置）。</p>
                      </div>
                    </header>
                    <div class="grid grid-cols-1 gap-3 md:grid-cols-2">
                      <FormField label="图片访问地址">
                        <template #label-extra>
                          <HelpTip text="用于生成图片结果的访问前缀地址。" />
                        </template>
                        <Input
                          v-model.trim="localSettings.base_url"
                          block
                          placeholder="https://example.com"
                        />
                      </FormField>

                      <FormField label="默认出口" class="md:col-span-2">
                        <template #label-extra>
                          <HelpTip text="账号个人代理、账号组代理优先于默认出口。可填写代理 URL、direct 或 group:代理组ID；完整选择可到代理管理维护。" />
                        </template>
                        <Input
                          v-model.trim="localSettings.proxy"
                          block
                          root-class="font-mono"
                          placeholder="http://127.0.0.1:7890"
                        />
                      </FormField>
                    </div>
                  </section>
                </div>
              </FormSection>

              <FormSection collapsible icon="mdi:shield-link-variant-outline" title="稳定代理 / Cloudflare 清障" subtitle="先看运行状态，再改开关与出站参数。">
                <div class="settings-block-stack">
                  <section class="settings-block settings-block--status">
                    <header class="settings-block__header">
                      <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:heart-pulse" /></span>
                      <div class="settings-block__headtext">
                        <p class="settings-block__title">运行状态</p>
                        <p class="settings-block__desc">只读摘要，保存配置后会刷新。</p>
                      </div>
                      <Button
                        size="xs"
                        variant="outline"
                        root-class="shrink-0"
                        :disabled="proxyRuntimeLoading"
                        @click="loadProxyRuntimeStatus(false)"
                      >
                        {{ proxyRuntimeLoading ? '刷新中...' : '刷新状态' }}
                      </Button>
                    </header>
                    <div class="settings-status-grid">
                      <div
                        v-for="item in proxyRuntimeSummaryItems"
                        :key="item.label"
                        class="settings-status-chip"
                      >
                        <p class="settings-status-chip__label">{{ item.label }}</p>
                        <p class="settings-status-chip__value">{{ item.value }}</p>
                      </div>
                    </div>
                    <p v-if="proxyRuntimeStatus?.cached_clearance_hosts?.length" class="settings-block__note">
                      已缓存：{{ proxyRuntimeStatus.cached_clearance_hosts.join(' / ') }}
                    </p>
                  </section>

                  <section class="settings-block">
                    <header class="settings-block__header">
                      <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:toggle-switch-outline" /></span>
                      <div class="settings-block__headtext">
                        <p class="settings-block__title">开关</p>
                        <p class="settings-block__desc">运行时、清障与启动预热。</p>
                      </div>
                    </header>
                    <div class="settings-check-grid">
                      <div class="settings-check-item">
                        <div class="settings-check-control">
                          <Checkbox v-model="localSettings.proxy_runtime.enabled">启用稳定代理运行时</Checkbox>
                          <HelpTip text="关闭时不会接管上游请求。" />
                        </div>
                      </div>
                      <div class="settings-check-item">
                        <div class="settings-check-control">
                          <Checkbox v-model="localSettings.proxy_runtime.clearance.enabled">启用 Cloudflare 清障</Checkbox>
                          <HelpTip text="只关闭清障时，可保留代理出站但不会注入 clearance。" />
                        </div>
                      </div>
                      <div class="settings-check-item">
                        <div class="settings-check-control">
                          <Checkbox v-model="localSettings.proxy_runtime.skip_ssl_verify">跳过上游 SSL 校验</Checkbox>
                          <HelpTip text="仅在代理或上游证书链异常时使用。" />
                        </div>
                      </div>
                      <div class="settings-check-item">
                        <div class="settings-check-control">
                          <Checkbox v-model="localSettings.proxy_runtime.clearance.warm_up_on_start">启动后预热 clearance</Checkbox>
                          <HelpTip text="服务启动后主动获取一次 clearance，减少首个请求等待。" />
                        </div>
                      </div>
                    </div>
                  </section>

                  <section class="settings-block">
                    <header class="settings-block__header">
                      <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:transit-connection-variant" /></span>
                      <div class="settings-block__headtext">
                        <p class="settings-block__title">出站与清障</p>
                        <p class="settings-block__desc">代理地址、清障方式与超时。</p>
                      </div>
                    </header>
                    <div class="grid grid-cols-1 gap-3 md:grid-cols-2">
                      <FormField label="出站方式">
                        <GroupedSelectMenu
                          v-model="localSettings.proxy_runtime.egress_mode"
                          :options="proxyRuntimeEgressOptions"
                          selected-indicator="none"
                          aria-label="稳定代理出站方式"
                          block
                        />
                      </FormField>

                      <FormField label="清障方式">
                        <GroupedSelectMenu
                          v-model="localSettings.proxy_runtime.clearance.mode"
                          :options="proxyClearanceModeOptions"
                          selected-indicator="none"
                          aria-label="Cloudflare 清障方式"
                          block
                        />
                      </FormField>

                      <FormField label="代理地址">
                        <template #label-extra>
                          <HelpTip text="稳定出站 HTTP 代理地址。" />
                        </template>
                        <Input
                          v-model.trim="localSettings.proxy_runtime.proxy_url"
                          block
                          root-class="font-mono"
                          placeholder="http://127.0.0.1:8118"
                        />
                      </FormField>

                      <FormField label="资源代理地址">
                        <Input
                          v-model.trim="localSettings.proxy_runtime.resource_proxy_url"
                          block
                          root-class="font-mono"
                          placeholder="留空则复用代理地址"
                        />
                      </FormField>

                      <FormField
                        v-if="localSettings.proxy_runtime.clearance.mode === 'flaresolverr'"
                        label="FlareSolverr URL"
                        class="md:col-span-2"
                      >
                        <Input
                          v-model.trim="localSettings.proxy_runtime.clearance.flaresolverr_url"
                          block
                          root-class="font-mono"
                          placeholder="http://127.0.0.1:8191"
                        />
                      </FormField>

                      <template v-if="localSettings.proxy_runtime.clearance.mode === 'manual'">
                        <FormField label="cf_clearance">
                          <Input
                            v-model.trim="localSettings.proxy_runtime.clearance.cf_clearance"
                            block
                            root-class="font-mono"
                            :placeholder="localSettings.proxy_runtime.clearance.has_cf_clearance ? '已保存，留空则沿用' : '手动填写 cf_clearance'"
                          />
                        </FormField>

                        <FormField label="Cookie">
                          <Input
                            v-model.trim="localSettings.proxy_runtime.clearance.cf_cookies"
                            block
                            root-class="font-mono"
                            :placeholder="localSettings.proxy_runtime.clearance.has_cf_cookies ? '已保存，留空则沿用' : '可粘贴完整 Cookie'"
                          />
                        </FormField>
                      </template>

                      <FormField label="User-Agent" class="md:col-span-2">
                        <Input
                          v-model.trim="localSettings.proxy_runtime.clearance.user_agent"
                          block
                          root-class="font-mono"
                          placeholder="Mozilla/5.0 ..."
                        />
                      </FormField>

                      <FormField label="清障超时">
                        <template #label-extra>
                          <HelpTip text="单位秒。" />
                        </template>
                        <Input
                          :model-value="clearanceTimeoutField.input.value"
                          type="number"
                          block
                          placeholder="60"
                          @update:model-value="clearanceTimeoutField.update"
                        />
                      </FormField>

                      <FormField label="缓存刷新间隔">
                        <template #label-extra>
                          <HelpTip text="单位秒，最小 60。" />
                        </template>
                        <Input
                          :model-value="clearanceRefreshIntervalField.input.value"
                          type="number"
                          block
                          placeholder="3600"
                          @update:model-value="clearanceRefreshIntervalField.update"
                        />
                      </FormField>
                    </div>
                  </section>
                </div>
              </FormSection>

              <FormSection collapsible icon="mdi:script-text-outline" title="全局附加指令与敏感词" subtitle="生图提示词前置约束与敏感词拦截。">
                <div class="settings-block-stack">
                  <section class="settings-block">
                    <header class="settings-block__header">
                      <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:message-text-outline" /></span>
                      <div class="settings-block__headtext">
                        <p class="settings-block__title">系统提示词</p>
                        <p class="settings-block__desc">可选的全局前置约束说明。</p>
                      </div>
                    </header>
                    <FormField label="全局附加提示词">
                      <textarea
                        v-model="localSettings.global_system_prompt"
                        rows="4"
                        class="ui-textarea-sm"
                        placeholder="可选：全局附加提示词约束"
                      ></textarea>
                    </FormField>
                  </section>
                  <section class="settings-block">
                    <header class="settings-block__header">
                      <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:shield-alert-outline" /></span>
                      <div class="settings-block__headtext">
                        <p class="settings-block__title">敏感词</p>
                        <p class="settings-block__desc">一行一个，命中即拒绝出图请求。</p>
                      </div>
                    </header>
                    <FormField label="敏感词列表">
                      <textarea
                        v-model="sensitiveWordsText"
                        rows="4"
                        class="ui-textarea-sm"
                        placeholder="一行一个，命中即拒绝"
                      ></textarea>
                    </FormField>
                  </section>
                </div>
              </FormSection>
            </div>

            <div class="space-y-4">
              <FormSection collapsible icon="mdi:broom" title="自动清理" subtitle="按天数清理本地图片与调用日志。">
                <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <FormField label="本地原图保留（天）">
                    <template #label-extra>
                      <HelpTip text="0 表示永久保留（按图片创建时间起算），与「图片存储 → 本地正式原图」双向实时同步；WebDAV 远端原图与缩略图缓存的独立保留期请在「图片存储」标签页配置。" />
                    </template>
                    <Input
                      :model-value="imageRetentionDaysField.input.value"
                      type="number"
                      block
                      placeholder="15"
                      @update:model-value="imageRetentionDaysField.update"
                      @blur="imageRetentionDaysField.commit"
                    />
                  </FormField>

                  <FormField label="日志自动清理">
                    <template #label-extra>
                      <HelpTip text="自动删除多少天前的控制台调用日志。" />
                    </template>
                    <Input
                      :model-value="logRetentionDaysField.input.value"
                      type="number"
                      block
                      placeholder="30"
                      @update:model-value="logRetentionDaysField.update"
                      @blur="logRetentionDaysField.commit"
                    />
                  </FormField>
                </div>
                <p class="mt-2 text-[11px] leading-4 text-muted-foreground">
                  {{ currentLocalRetentionDays === 0 ? '本地原图：永久保留' : `本地原图：保留 ${currentLocalRetentionDays} 天` }}
                  ·
                  <button
                    type="button"
                    class="font-medium text-primary underline-offset-2 hover:underline"
                    @click="navigateToSettingsTab('storage')"
                  >
                    前往「图片存储」设置三通道独立保留策略
                  </button>
                </p>
              </FormSection>

              <FormSection collapsible icon="mdi:image-multiple-outline" title="图片任务" subtitle="跨渠道并发与图片放大后处理；渠道专属超时在各渠道页。">
                <div class="settings-block-stack">
                  <section class="settings-block">
                    <header class="settings-block__header">
                      <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:timer-sand" /></span>
                      <div class="settings-block__headtext">
                        <p class="settings-block__title">并发</p>
                        <p class="settings-block__desc">跨渠道的单账号图片并发上限。</p>
                      </div>
                    </header>
                    <FormField label="单账号图片并发">
                      <template #label-extra>
                        <HelpTip text="限制每个账号同时处理的图片请求数量。" />
                      </template>
                      <Input
                        :model-value="imageAccountConcurrencyField.input.value"
                        type="number"
                        block
                        placeholder="3"
                        @update:model-value="imageAccountConcurrencyField.update"
                      />
                    </FormField>
                  </section>

                  <section class="settings-block">
                    <header class="settings-block__header">
                      <span class="settings-block__icon" aria-hidden="true"><Icon icon="mdi:image-size-select-large" /></span>
                      <div class="settings-block__headtext">
                        <p class="settings-block__title">图片放大</p>
                        <p class="settings-block__desc">本地 Lanczos 重采样放大；默认关闭。</p>
                      </div>
                    </header>
                    <div class="settings-check-grid settings-check-grid--single">
                      <div class="settings-check-item">
                        <div class="settings-check-control">
                          <Checkbox
                            :model-value="Boolean(localSettings.image_upscale_enabled)"
                            @update:model-value="localSettings.image_upscale_enabled = Boolean($event)"
                          >
                            启用图片放大
                          </Checkbox>
                          <HelpTip text="开启后按所选引擎对出图结果做放大后处理。" />
                        </div>
                      </div>
                    </div>
                    <div class="mt-3">
                      <FormField label="放大引擎">
                        <GroupedSelectMenu
                          :model-value="localSettings.image_upscale_engine || 'sharp_lanczos3'"
                          :options="imageUpscaleEngineOptions"
                          selected-indicator="none"
                          aria-label="图片放大引擎"
                          block
                          :disabled="!localSettings.image_upscale_enabled"
                          @update:model-value="localSettings.image_upscale_engine = String($event)"
                        />
                      </FormField>
                    </div>
                  </section>
                </div>
              </FormSection>

              <FormSection collapsible icon="mdi:account-cog-outline" title="账号策略（全局默认）" subtitle="未按渠道覆盖时使用；各渠道页可单独覆盖。">
                <div class="settings-check-grid settings-check-grid--single">
                  <div class="settings-check-item">
                    <div class="settings-check-control">
                      <Checkbox v-model="localSettings.auto_remove_invalid_accounts">自动移除异常账号</Checkbox>
                      <HelpTip text="全局默认。渠道页选择「跟随全局」时使用本项。" />
                    </div>
                  </div>
                  <div class="settings-check-item">
                    <div class="settings-check-control">
                      <Checkbox v-model="localSettings.auto_remove_rate_limited_accounts">自动移除额度耗尽账号</Checkbox>
                      <HelpTip text="全局默认。只有远程明确确认图片额度为 0 时才会处理；渠道页可覆盖。" />
                    </div>
                  </div>
                </div>
                <p class="mt-3 text-xs leading-5 text-muted-foreground">
                  ChatGPT / Vivify / igly 渠道页的账号策略优先；未单独设置则回落此处。
                </p>
              </FormSection>

              <FormSection collapsible icon="mdi:console" title="控制台日志级别" subtitle="至少保留一类级别；全不选时回落默认 info / warning / error。">
                <div class="settings-check-grid settings-check-grid--single">
                  <div
                    v-for="level in logLevelOptions"
                    :key="level"
                    class="settings-check-item"
                  >
                    <div class="settings-check-control">
                      <Checkbox
                        :model-value="localSettings.log_levels.includes(level)"
                        @update:model-value="setLogLevel(level, Boolean($event))"
                      >
                        {{ level }}
                      </Checkbox>
                      <HelpTip v-if="level === 'debug'" text="不选择任何级别时使用默认 info / warning / error。" />
                    </div>
                  </div>
                </div>
              </FormSection>
            </div>
          </div>
        </div>

        <SettingsImageErrorsPanel
          v-else-if="activeSettingsTab === 'image-errors'"
          :settings="localSettings"
        />

        <!-- 三保留渠道独立设置面板（chatgpt / vivify / igly） -->
        <template v-else-if="activeChannelSettingsId && localSettings">
          <component
            :is="activeChannelSettingsPanel"
            v-if="activeChannelSettingsPanel"
            :settings="localSettings"
          />
          <div v-else class="space-y-4">
            <SurfaceBox density="compact">
              <p class="text-xs leading-5 text-muted-foreground">
                渠道「{{ activeChannelSettingsName }}」暂无独立设置面板。
              </p>
            </SurfaceBox>
          </div>
        </template>

        <SettingsStoragePanel
          v-else-if="activeSettingsTab === 'storage' && localSettings.image_storage"
          :image-storage="localSettings.image_storage"
          :ai-review="localSettings.ai_review"
          :require-saved-settings="requireSavedSettings"
        />

        <div v-else-if="activeSettingsTab === 'backup' && localSettings.backup" class="space-y-4">
          <SettingsBackupPanel
            :backup="localSettings.backup"
            :require-saved-settings="requireSavedSettings"
          />
        </div>
      </div>
    </PagePanel>

    <!-- 修改管理员密码弹窗 -->
    <ModalShell
      :open="isPasswordModalOpen"
      max-width="28rem"
      :z-index="140"
      panel-class="p-6"
      close-on-backdrop
      @close="closePasswordModal"
    >
      <ModalHeader
        title="修改管理员密码"
        subtitle="提交成功后当前管理员会话将立即注销，需使用新密码重新登录。"
        title-class="ui-subsection-title"
        :bordered="false"
        flush
        @close="closePasswordModal"
      />
      <form class="mt-4 space-y-4" @submit.prevent="submitPasswordChange">
        <FormField label="当前管理员密码">
          <Input
            v-model="passwordForm.currentPassword"
            type="password"
            autocomplete="current-password"
            block
            placeholder="输入当前管理员密码"
            :disabled="isChangingPassword"
          />
        </FormField>
        <FormField label="新管理员密码">
          <Input
            v-model="passwordForm.newPassword"
            type="password"
            autocomplete="new-password"
            block
            placeholder="至少 8 位且不能与当前密码相同"
            :disabled="isChangingPassword"
          />
        </FormField>
        <FormField label="确认新密码">
          <Input
            v-model="passwordForm.confirmPassword"
            type="password"
            autocomplete="new-password"
            block
            placeholder="再次输入新密码"
            :disabled="isChangingPassword"
          />
        </FormField>
        <ModalFooter class="mt-6" :bordered="false" flush>
          <Button type="button" size="sm" variant="outline" :disabled="isChangingPassword" @click="closePasswordModal">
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
  </div>
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, onActivated, onMounted, reactive, ref, unref, watch, type Component } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { storeToRefs } from 'pinia'
import { Button, Checkbox, FormField, HelpTip, Input } from 'nanocat-ui'
import { Icon } from '@iconify/vue'
import FormSection from '@/components/ai/FormSection.vue'
import ModalFooter from '@/components/ai/ModalFooter.vue'
import ModalHeader from '@/components/ai/ModalHeader.vue'
import ModalShell from '@/components/ai/ModalShell.vue'
import GroupedSelectMenu from '@/components/ui/GroupedSelectMenu.vue'
import {
  normalizeProxyRuntime,
  prepareSettingsForEdit,
  prepareSettingsForSave,
  prepareSettingsPatch,
  validatePublicBaseUrl,
  validateWebDAVRootPath,
} from '@/api/settings'
import { proxyApi, type ProxyRuntimeStatus } from '@/api/proxy'
import { useChannels } from '@/composables/useChannels'
import { useModelCatalog } from '@/composables/useModelCatalog'
import { runWithForcedNavigationBypass, useUnsavedGuard } from '@/composables/useUnsavedGuard'
import { channelShortName, getChannel, listChannels } from '@/config/channels'
import { useConfirmDialog } from '@/composables/useConfirmDialog'
import {
  getPageByName,
  SETTINGS_PAGE_BY_TAB,
  SETTINGS_TAB_PAGES,
  type SettingsTabId,
} from '@/router/pages'
import { buildSettingsTarget } from '@/router/target'
import { useAuthStore } from '@/stores/auth'
import { useSettingsStore } from '@/stores/settings'
import { useToast } from '@/composables/useToast'
import ConsoleSegmentedTabs from '@/components/ai/ConsoleSegmentedTabs.vue'
import PageLoadingState from '@/components/ai/PageLoadingState.vue'
import PagePanel from '@/components/ai/PagePanel.vue'
import StateBlock from '@/components/ai/StateBlock.vue'
import SurfaceBox from '@/components/ai/SurfaceBox.vue'
import SettingsBackupPanel from '@/views/settings/SettingsBackupPanel.vue'
import SettingsSecurityPanel from '@/views/settings/SettingsSecurityPanel.vue'
import type { Settings } from '@/types/api'

const SettingsImageErrorsPanel = defineAsyncComponent(() => import('@/views/settings/SettingsImageErrorsPanel.vue'))
const SettingsStoragePanel = defineAsyncComponent(() => import('@/views/settings/SettingsStoragePanel.vue'))
const SettingsApiDocsPanel = defineAsyncComponent(() => import('@/views/settings/SettingsApiDocsPanel.vue'))

const channelSettingsPanels = new Map<string, Component>([
  ['chatgpt', defineAsyncComponent(() => import('@/views/settings/SettingsChatGptPanel.vue'))],
  ['vivify', defineAsyncComponent(() => import('@/views/settings/SettingsVivifyPanel.vue'))],
  ['igly', defineAsyncComponent(() => import('@/views/settings/SettingsIglyPanel.vue'))],
])

type NumberFieldBinding = {
  input: ReturnType<typeof ref<string>>
  update: (value: string) => void
  commit: () => void
}

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const settingsStore = useSettingsStore()
const { settings } = storeToRefs(settingsStore)
const toast = useToast()
const confirmDialog = useConfirmDialog()
const { loadChannels } = useChannels()
const { loadModelCatalog } = useModelCatalog(() => settings.value)

const localSettings = ref<Settings | null>(null)
const savedSettingsBaseline = ref<Settings | null>(null)
const securityPanelRef = ref<InstanceType<typeof SettingsSecurityPanel> | null>(null)
const isSaving = ref(false)
const settingsLoadError = ref('')
const proxyRuntimeLoading = ref(false)
const proxyRuntimeStatus = ref<ProxyRuntimeStatus | null>(null)
let hasActivatedOnce = false

const activeSettingsTab = computed<SettingsTabId>(() => {
  const fromMeta = String(route.meta?.settingsTab || '').trim() as SettingsTabId
  if (fromMeta && SETTINGS_PAGE_BY_TAB.has(fromMeta)) {
    return fromMeta
  }
  const fromPage = getPageByName(route.name)?.settingsTab
  if (fromPage && SETTINGS_PAGE_BY_TAB.has(fromPage)) {
    return fromPage
  }
  return 'basic'
})

const isPasswordModalOpen = ref(false)
const isChangingPassword = ref(false)
const passwordForm = reactive({
  currentPassword: '',
  newPassword: '',
  confirmPassword: '',
})

function openPasswordModal() {
  passwordForm.currentPassword = ''
  passwordForm.newPassword = ''
  passwordForm.confirmPassword = ''
  isPasswordModalOpen.value = true
}

function closePasswordModal() {
  if (isChangingPassword.value) return
  isPasswordModalOpen.value = false
  passwordForm.currentPassword = ''
  passwordForm.newPassword = ''
  passwordForm.confirmPassword = ''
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
    passwordForm.currentPassword = ''
    passwordForm.newPassword = ''
    passwordForm.confirmPassword = ''
    toast.success('管理员密码已更新，请使用新密码重新登录。')
    await runWithForcedNavigationBypass(() => router.replace({ name: 'login' }))
  } catch (error: any) {
    toast.error(error?.message || '修改管理员密码失败。')
  } finally {
    isChangingPassword.value = false
  }
}

const settingsTabs = computed(() => {
  // 订阅渠道注册表变化以在加载完成后增强渠道显示名，但不影响固定 9 栏目顺序与深链解析
  void listChannels()
  return SETTINGS_TAB_PAGES.map((page) => {
    const channelLabel = page.channelId
      ? channelShortName(getChannel(page.channelId))
      : ''
    return {
      value: page.settingsTab!,
      label: channelLabel || page.tabLabel || page.title,
    }
  })
})

const activeChannelSettingsId = computed<string | null>(() => {
  const tab = String(activeSettingsTab.value || '')
  if (tab.startsWith('channel:')) return tab.slice('channel:'.length) || null
  if (getChannel(tab)) return tab
  return null
})

const activeChannelSettingsPanel = computed<Component | null>(() => {
  const id = activeChannelSettingsId.value
  if (!id) return null
  return channelSettingsPanels.get(id) || null
})

const activeChannelSettingsName = computed(() => {
  const id = activeChannelSettingsId.value
  if (!id) return ''
  const descriptor = getChannel(id)
  return channelShortName(descriptor) || id
})

const logLevelOptions = ['debug', 'info', 'warning', 'error']

const imageUpscaleEngineOptions = [
  { label: 'sharp_lanczos3', value: 'sharp_lanczos3' },
  { label: 'pillow_lanczos', value: 'pillow_lanczos' },
]

const proxyRuntimeEgressOptions = [
  { label: '直连', value: 'direct' },
  { label: '单代理', value: 'single_proxy' },
]

const proxyClearanceModeOptions = [
  { label: '关闭', value: 'none' },
  { label: 'FlareSolverr', value: 'flaresolverr' },
  { label: '手动 Cookie', value: 'manual' },
]

const proxyRuntimeSummaryItems = computed(() => {
  const status = proxyRuntimeStatus.value
  return [
    { label: '运行时', value: status ? (status.enabled ? '已启用' : '关闭') : '-' },
    { label: '出站方式', value: status ? (status.egress_mode === 'single_proxy' ? '单代理' : '直连') : '-' },
    { label: '代理', value: status ? (status.has_proxy ? '已配置' : '未配置') : '-' },
    { label: '清障', value: status ? (status.clearance_enabled ? `已启用 / ${status.clearance_mode}` : '关闭') : '-' },
    { label: '缓存', value: status ? (status.has_clearance_bundle ? '已有 clearance' : '暂无缓存') : '-' },
  ]
})

const sensitiveWordsText = computed({
  get: () => (localSettings.value?.sensitive_words || []).join('\n'),
  set: (value: string) => {
    if (!localSettings.value) return
    localSettings.value.sensitive_words = value
      .split(/\r?\n/)
      .map((item) => item.trim())
      .filter(Boolean)
  },
})

const numberValue = (value: unknown, fallback: number, min: number, max?: number): number => {
  if (
    value === null ||
    value === undefined ||
    typeof value === 'boolean' ||
    (typeof value === 'string' && value.trim() === '')
  ) {
    return fallback
  }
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

  const commit = () => {
    const trimmed = input.value.trim()
    const min = options.min ?? 0
    const fallback = options.fallback ?? getter()
    const parsed = trimmed === '' ? fallback : Number(trimmed)
    const next = options.integer
      ? intValue(parsed, fallback, min, options.max)
      : numberValue(parsed, fallback, min, options.max)
    setter(next)
    input.value = String(next)
  }

  return { input, update, commit }
}

const settingsFingerprint = (value: Settings | null | undefined): string => (
  value ? JSON.stringify(prepareSettingsForSave(value)) : ''
)

const hasUnsavedSettings = computed(() => {
  if (!localSettings.value || !savedSettingsBaseline.value) return false
  return settingsFingerprint(localSettings.value) !== settingsFingerprint(savedSettingsBaseline.value)
})

function discardUnsavedSettings() {
  if (!savedSettingsBaseline.value) return
  localSettings.value = prepareSettingsForEdit(savedSettingsBaseline.value)
}

function discardActiveDrafts() {
  discardUnsavedSettings()
  securityPanelRef.value?.discardDraft()
}

function handleForcedCleanup() {
  isPasswordModalOpen.value = false
  passwordForm.currentPassword = ''
  passwordForm.newPassword = ''
  passwordForm.confirmPassword = ''
  discardUnsavedSettings()
  securityPanelRef.value?.forceCleanup()
}

const { runInternalValidationNavigation } = useUnsavedGuard({
  guardRouteUpdate: true,
  isDirty: () => hasUnsavedSettings.value || Boolean(unref(securityPanelRef.value?.hasUnsavedChanges)),
  onDiscard: discardActiveDrafts,
  onForcedCleanup: handleForcedCleanup,
  updateMessage: '当前有未保存的更改。切换栏目将丢弃这些更改，是否继续？',
  leaveMessage: '当前有未保存的更改。离开页面将丢弃这些更改，是否继续？',
})

function navigateToSettingsTab(target: SettingsTabId) {
  if (!target || target === activeSettingsTab.value || !SETTINGS_PAGE_BY_TAB.has(target)) return
  void router.push(buildSettingsTarget(target))
}

function handleSettingsTabChange(nextTab: string | number) {
  const target = String(nextTab || '').trim() as SettingsTabId
  navigateToSettingsTab(target)
}

function requireSavedSettings(actionLabel: string) {
  if (!localSettings.value) return false
  if (hasUnsavedSettings.value) {
    toast.warning(`请先保存设置，再${actionLabel}`)
    return false
  }
  return true
}

const currentLocalRetentionDays = computed(() => (
  localSettings.value?.image_storage?.local_retention_days
  ?? localSettings.value?.image_retention_days
  ?? 15
))

const imageRetentionDaysField = createNumberField(
  () => currentLocalRetentionDays.value,
  (value) => {
    if (!localSettings.value) return
    localSettings.value.image_retention_days = value
    if (localSettings.value.image_storage) {
      localSettings.value.image_storage.local_retention_days = value
    }
  },
  { integer: true, min: 0, fallback: 15 },
)

watch(
  () => localSettings.value?.image_storage?.local_retention_days,
  (nextDays, prevDays) => {
    if (!localSettings.value || typeof nextDays !== 'number' || !Number.isFinite(nextDays)) return
    const baseline = savedSettingsBaseline.value
    if (
      baseline &&
      nextDays === baseline.image_storage?.local_retention_days &&
      (prevDays === undefined || localSettings.value.image_retention_days === baseline.image_retention_days)
    ) {
      return
    }
    if (localSettings.value.image_retention_days !== nextDays) {
      localSettings.value.image_retention_days = nextDays
    }
  },
)
const logRetentionDaysField = createNumberField(
  () => localSettings.value?.log_retention_days ?? 30,
  (value) => {
    if (!localSettings.value) return
    localSettings.value.log_retention_days = value
  },
  { integer: true, min: 1, fallback: 30 },
)
const imageAccountConcurrencyField = createNumberField(
  () => localSettings.value?.image_account_concurrency ?? 3,
  (value) => {
    if (!localSettings.value) return
    localSettings.value.image_account_concurrency = value
  },
  { integer: true, min: 1, fallback: 3 },
)
const clearanceTimeoutField = createNumberField(
  () => localSettings.value?.proxy_runtime?.clearance.timeout_sec ?? 60,
  (value) => {
    if (!localSettings.value) return
    localSettings.value.proxy_runtime = normalizeProxyRuntime(localSettings.value.proxy_runtime)
    localSettings.value.proxy_runtime.clearance.timeout_sec = value
  },
  { integer: true, min: 1, fallback: 60 },
)
const clearanceRefreshIntervalField = createNumberField(
  () => localSettings.value?.proxy_runtime?.clearance.refresh_interval ?? 3600,
  (value) => {
    if (!localSettings.value) return
    localSettings.value.proxy_runtime = normalizeProxyRuntime(localSettings.value.proxy_runtime)
    localSettings.value.proxy_runtime.clearance.refresh_interval = value
  },
  { integer: true, min: 60, fallback: 3600 },
)

function setLogLevel(level: string, enabled: boolean) {
  if (!localSettings.value) return
  const current = Array.isArray(localSettings.value.log_levels)
    ? localSettings.value.log_levels
    : []
  localSettings.value.log_levels = enabled
    ? Array.from(new Set([...current, level]))
    : current.filter((item) => item !== level)
}

async function loadProxyRuntimeStatus(silent = false) {
  proxyRuntimeLoading.value = true
  try {
    const response = await proxyApi.getRuntime()
    proxyRuntimeStatus.value = response.status
    if (localSettings.value && !localSettings.value.proxy_runtime) {
      localSettings.value.proxy_runtime = normalizeProxyRuntime(response.runtime)
    }
  } catch (error: any) {
    proxyRuntimeStatus.value = null
    if (!silent) toast.error(error.message || '加载稳定代理状态失败')
  } finally {
    proxyRuntimeLoading.value = false
  }
}

async function persistSettings(showToast = false) {
  if (!localSettings.value) return null
  const payload = prepareSettingsPatch(localSettings.value, savedSettingsBaseline.value)
  const result = await settingsStore.updateSettingsPatch(payload)
  if (result.config) {
    const next = prepareSettingsForEdit(result.config)
    localSettings.value = next
    savedSettingsBaseline.value = prepareSettingsForEdit(next)
  }
  await Promise.all([
    loadProxyRuntimeStatus(true),
    loadChannels(true),
    loadModelCatalog(true),
  ])
  if (showToast) toast.success('设置保存成功')
  return result
}

watch(settings, (value) => {
  if (!value) return
  const next = prepareSettingsForEdit(value)
  if (localSettings.value && savedSettingsBaseline.value && hasUnsavedSettings.value) {
    return
  }
  localSettings.value = next
  savedSettingsBaseline.value = prepareSettingsForEdit(next)
}, { immediate: true })

const reloadSettings = async (forceResetDraft = false) => {
  settingsLoadError.value = ''
  try {
    await Promise.all([
      settingsStore.loadSettings(),
      loadChannels(true),
      loadModelCatalog(true),
    ])
    if (
      settings.value &&
      (forceResetDraft || !hasUnsavedSettings.value || !localSettings.value || !savedSettingsBaseline.value)
    ) {
      const next = prepareSettingsForEdit(settings.value)
      localSettings.value = next
      savedSettingsBaseline.value = prepareSettingsForEdit(next)
    }
    await loadProxyRuntimeStatus(true)
  } catch (error: any) {
    settingsLoadError.value = error.message || '设置加载失败'
    toast.error(settingsLoadError.value)
  }
}

const handleManualReload = async () => {
  if (hasUnsavedSettings.value) {
    const confirmed = await confirmDialog.ask({
      title: '未保存的更改',
      message: '当前设置有未保存的更改。刷新将丢弃这些更改并重新加载最新配置，是否继续？',
      confirmText: '丢弃并继续',
      cancelText: '取消',
    })
    if (!confirmed) return
    discardUnsavedSettings()
  }
  await reloadSettings(true)
}

function shouldSkipActivatedReload() {
  return Boolean(
    hasUnsavedSettings.value ||
    isSaving.value ||
    settingsStore.isLoading,
  )
}

onMounted(async () => {
  await reloadSettings()
})

onActivated(() => {
  if (!hasActivatedOnce) {
    hasActivatedOnce = true
    return
  }
  if (shouldSkipActivatedReload()) return
  void reloadSettings()
})

const handleSave = async () => {
  if (!localSettings.value) return
  const storage = localSettings.value.image_storage
  if (storage) {
    const publicBaseErr = validatePublicBaseUrl(storage.public_base_url)
    if (publicBaseErr) {
      toast.error(publicBaseErr)
      await runInternalValidationNavigation(() => router.push(buildSettingsTarget('storage')))
      return
    }
    for (const node of storage.nodes) {
      const rootErr = validateWebDAVRootPath(node.root_path)
      if (rootErr) {
        toast.error(`节点「${node.name || node.id}」：${rootErr}`)
        await runInternalValidationNavigation(() => router.push(buildSettingsTarget('storage')))
        return
      }
    }
  }
  if (storage && (storage.mode === 'webdav' || storage.mode === 'both')) {
    const defaultNode = storage.nodes.find((item) => item.id === storage.default_node_id)
    if (!defaultNode || !defaultNode.enabled || !defaultNode.url.trim()) {
      toast.error('当前图片存储模式需要指定一个已启用的默认 WebDAV 节点，请先在「图片存储」标签页配置。')
      await runInternalValidationNavigation(() => router.push(buildSettingsTarget('storage')))
      return
    }
    if (!(defaultNode.password.trim() || defaultNode.has_password)) {
      toast.error(`默认 WebDAV 节点「${defaultNode.name || defaultNode.id}」尚未配置密码，请先在「图片存储」标签页补全密码后再保存。`)
      await runInternalValidationNavigation(() => router.push(buildSettingsTarget('storage')))
      return
    }
  }
  const confirmed = await confirmDialog.ask({
    title: '确认保存系统设置',
    message: '即将保存当前系统设置，可能影响渠道开关、并发、存储和备份策略。是否继续？',
    confirmText: '保存',
    cancelText: '取消',
  })
  if (!confirmed) return

  isSaving.value = true
  try {
    await persistSettings(true)
  } catch (error: any) {
    toast.error(error.message || '保存失败')
  } finally {
    isSaving.value = false
  }
}
</script>

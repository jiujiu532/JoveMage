<template>
  <div class="space-y-4">
    <FormSection collapsible icon="mdi:api" title="接口接入" subtitle="外部应用按 OpenAI 兼容图片网关接入，使用独立 API 密钥做 Bearer 鉴权。">
      <div class="settings-kv-grid">
        <div class="settings-kv-item">
          <p class="settings-kv-label">服务地址</p>
          <p class="settings-kv-value">{{ serviceBaseUrl }}</p>
        </div>
        <div class="settings-kv-item">
          <p class="settings-kv-label">Base URL（OpenAI SDK）</p>
          <p class="settings-kv-value">{{ openAIBaseUrl }}</p>
        </div>
        <div class="settings-kv-item">
          <p class="settings-kv-label">API Key 占位符</p>
          <p class="settings-kv-value font-mono">{{ apiKeyPlaceholder }}</p>
        </div>
        <div class="settings-kv-item">
          <p class="settings-kv-label">请求头</p>
          <p class="settings-kv-value font-mono">Authorization: Bearer {{ apiKeyPlaceholder }}</p>
        </div>
      </div>
      <p class="mt-3 text-xs text-muted-foreground">
        在侧栏「API 密钥」页面（/keys）创建独立调用密钥；为保障安全，此处绝不读取或回显任何已签发密钥或当前管理员会话凭据。
      </p>
    </FormSection>

    <FormSection collapsible icon="mdi:book-open-page-variant-outline" title="对外业务接口" subtitle="网关仅保留以下三个图片相关 OpenAI 兼容接口。">
      <div class="settings-doc-list">
        <details
          v-for="item in apiDocItems"
          :key="item.path"
          class="settings-doc-item"
          open
        >
          <summary class="settings-doc-summary">
            <span class="min-w-0">
              <span class="block text-sm font-medium text-foreground">{{ item.title }}</span>
              <span class="mt-1 block truncate font-mono text-xs text-muted-foreground">{{ item.method }} {{ item.path }}</span>
            </span>
            <span class="settings-doc-hint">示例</span>
          </summary>
          <div class="settings-doc-body">
            <p class="text-xs leading-5 text-muted-foreground">{{ item.description }}</p>
            <pre class="settings-doc-code">{{ item.example }}</pre>
          </div>
        </details>
      </div>
    </FormSection>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted } from 'vue'
import FormSection from '@/components/ai/FormSection.vue'
import { useModelCatalog } from '@/composables/useModelCatalog'
import { useSettingsStore } from '@/stores/settings'

const settingsStore = useSettingsStore()
const { imageModels, loadModelCatalog } = useModelCatalog(() => settingsStore.settings)

const apiKeyPlaceholder = '<YOUR_API_KEY>'
const serviceBaseUrl = computed(() => (typeof window !== 'undefined' ? window.location.origin : 'http://localhost:7860'))
const openAIBaseUrl = computed(() => `${serviceBaseUrl.value.replace(/\/$/, '')}/v1`)
const chatGptImageModel = computed(() => (
  String(settingsStore.settings?.image_model_name || '').trim()
  || imageModels.value[0]
  || 'gpt-image-2.6'
))

const apiDocItems = computed(() => [
  {
    title: '图片模型列表',
    method: 'GET',
    path: '/v1/models',
    description: `返回当前 API 密钥授权范围内已启用渠道的图片模型列表（ChatGPT 对外模型可在「ChatGPT」设置页配置，当前模型 ${chatGptImageModel.value}；Vivify 与 igly 照旧提供各自模型）。`,
    example: `curl ${openAIBaseUrl.value}/models \\\n  -H "Authorization: Bearer ${apiKeyPlaceholder}"`,
  },
  {
    title: '文生图（图片生成）',
    method: 'POST',
    path: '/v1/images/generations',
    description: `标准图片生成接口，支持 model、prompt、n、size、quality、response_format（url 或 b64_json）等参数。调用 ChatGPT 模型（当前模型 ${chatGptImageModel.value}）时按账号能力与 API 密钥授权自动分流 Web / Codex；Vivify（vivify-*）与 igly（igly-*）照旧支持文生图。`,
    example: `curl ${openAIBaseUrl.value}/images/generations \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${apiKeyPlaceholder}" \\\n  -d '{"model":"${chatGptImageModel.value}","prompt":"一张包豪斯几何构成海报，暖白纸面与深蓝红块","n":1,"size":"1024x1024"}'`,
  },
  {
    title: '参考图编辑（图生图）',
    method: 'POST',
    path: '/v1/images/edits',
    description: `基于参考图与可选蒙版的图片编辑接口（支持 multipart/form-data 上传 image 与可选 mask；ChatGPT 渠道当前模型 ${chatGptImageModel.value}，按账号与密钥授权自动分流 Web / Codex 线路）。`,
    example: `curl ${openAIBaseUrl.value}/images/edits \\\n  -H "Authorization: Bearer ${apiKeyPlaceholder}" \\\n  -F "model=${chatGptImageModel.value}" \\\n  -F "prompt=保留主体构图，改为夜间霓虹光影" \\\n  -F "image=@./reference.png"`,
  },
])

onMounted(() => {
  void loadModelCatalog()
})
</script>

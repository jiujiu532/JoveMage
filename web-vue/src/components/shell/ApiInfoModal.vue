<template>
  <ModalShell
    :open="open"
    max-width="34rem"
    :z-index="100"
    panel-class="p-6"
    close-on-backdrop
    @close="emit('close')"
  >
    <ModalHeader
      title="图片网关接口信息"
      subtitle="仅暴露标准 OpenAI 兼容图片网关接口，使用独立 API 密钥鉴权。"
      title-class="ui-subsection-title"
      :bordered="false"
      flush
      @close="emit('close')"
    />

    <div class="mt-4 space-y-3 text-sm">
      <div>
        <p class="text-xs text-muted-foreground">服务根地址</p>
        <div class="mt-1 flex items-start gap-2">
          <ValueSurface
            tag="p"
            mono
            break-mode="all"
            root-class="min-w-0 flex-1"
          >
            {{ apiBaseUrl }}
          </ValueSurface>
          <Button
            size="sm"
            variant="outline"
            root-class="shrink-0 text-[11px] text-muted-foreground"
            @click="copyText(apiBaseUrl)"
          >
            复制
          </Button>
        </div>
      </div>

      <div>
        <p class="text-xs text-muted-foreground">OpenAI SDK Base URL</p>
        <div class="mt-1 flex items-start gap-2">
          <ValueSurface
            tag="p"
            mono
            break-mode="all"
            root-class="min-w-0 flex-1"
          >
            {{ apiSdkUrl }}
          </ValueSurface>
          <Button
            size="sm"
            variant="outline"
            root-class="shrink-0 text-[11px] text-muted-foreground"
            @click="copyText(apiSdkUrl)"
          >
            复制
          </Button>
        </div>
      </div>

      <div>
        <p class="text-xs text-muted-foreground">对外业务端点（仅保留以下三项）</p>
        <div class="mt-1 space-y-1.5 rounded-sm border border-border bg-background px-3 py-2.5 font-mono text-xs text-foreground">
          <div class="flex items-center justify-between gap-2">
            <span>GET /v1/models</span>
            <span class="font-sans text-[11px] text-muted-foreground">模型列表</span>
          </div>
          <div class="flex items-center justify-between gap-2">
            <span>POST /v1/images/generations</span>
            <span class="font-sans text-[11px] text-muted-foreground">文生图</span>
          </div>
          <div class="flex items-center justify-between gap-2">
            <span>POST /v1/images/edits</span>
            <span class="font-sans text-[11px] text-muted-foreground">参考图编辑</span>
          </div>
        </div>
      </div>

      <div>
        <p class="text-xs text-muted-foreground">可用图片模型</p>
        <div class="mt-1 rounded-sm border border-border bg-background px-3 py-2.5 text-xs">
          <div class="flex flex-wrap gap-2 text-foreground">
            <MetaChip
              v-for="model in supportedImageModels"
              :key="`image-${model}`"
              size="xs"
            >
              {{ model }}
            </MetaChip>
          </div>
        </div>
      </div>

      <div>
        <p class="text-xs text-muted-foreground">请求头鉴权模板</p>
        <div class="mt-1 flex items-start gap-2">
          <ValueSurface
            tag="p"
            mono
            break-mode="all"
            root-class="min-w-0 flex-1"
          >
            {{ authHeaderTemplate }}
          </ValueSurface>
          <Button
            size="sm"
            variant="outline"
            root-class="shrink-0 text-[11px] text-muted-foreground"
            @click="copyText(authHeaderTemplate)"
          >
            复制
          </Button>
        </div>
        <p class="mt-1 text-[11px] text-muted-foreground">
          请前往侧栏「API 密钥」页面（/keys）签发或轮换外部调用密钥；完整明文仅在创建或轮换当下展示一次。
        </p>
      </div>
    </div>

    <ModalFooter class="mt-6" :bordered="false" flush>
      <Button
        size="xs"
        variant="primary"
        root-class="min-w-14 justify-center"
        @click="emit('close')"
      >
        知道了
      </Button>
    </ModalFooter>
  </ModalShell>
</template>

<script setup lang="ts">
import { Button, ValueSurface } from 'nanocat-ui'
import MetaChip from '@/components/ai/MetaChip.vue'
import ModalFooter from '@/components/ai/ModalFooter.vue'
import ModalHeader from '@/components/ai/ModalHeader.vue'
import ModalShell from '@/components/ai/ModalShell.vue'
import { useClipboard } from '@/composables/useClipboard'

defineProps<{
  open: boolean
  apiBaseUrl: string
  apiSdkUrl: string
  supportedImageModels: string[]
}>()

const emit = defineEmits<{
  close: []
}>()

const authHeaderTemplate = 'Authorization: Bearer <YOUR_API_KEY>'
const { copy } = useClipboard()

async function copyText(value: string) {
  const text = String(value || '').trim()
  if (!text) return
  await copy(text, { error: '复制失败，请手动复制' })
}
</script>

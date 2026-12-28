<template>
  <div class="space-y-6">
    <PagePanel>
      <PanelHeader title="接口文档">
        <template #copy>
          <p class="mt-1 text-xs text-muted-foreground">
            JoveMage 专注于纯图片网关（2API），本页说明对外保留的三个业务接口、渠道线路能力与运维安全边界。
          </p>
        </template>
      </PanelHeader>

      <div class="mt-6">
        <ConsoleSegmentedTabs v-model="activeTab" :options="tabs" aria-label="文档标签" />
      </div>

      <div class="mt-6 space-y-6 text-sm text-foreground">
        <div v-if="activeTab === 'api'" class="space-y-6">
          <InfoCard title="鉴权隔离模型" density="roomy">
            <p class="text-xs leading-6 text-muted-foreground">
              管理台与对外业务 API 采用严格分离的双轨鉴权：管理台仅面向单一管理员，通过服务端签名
              <code class="font-mono text-foreground">HttpOnly</code> 会话 Cookie 与
              <code class="font-mono text-foreground">X-CSRF-Token</code> 保护；外部程序调用
              <code class="font-mono text-foreground">/v1/*</code> 接口时使用「API 密钥」（<code class="font-mono text-foreground">/keys</code>）签发的独立密钥，通过请求头
              <code class="font-mono text-foreground">Authorization: Bearer &lt;YOUR_API_KEY&gt;</code> 传入。API 密钥不可登录管理台或访问任何
              <code class="font-mono text-foreground">/api/*</code> 管理接口。
            </p>
          </InfoCard>

          <InfoCard tag="article" title="可用图片模型（三渠道）" tone="muted">
            <div class="flex flex-wrap gap-2">
              <MetaChip v-for="model in imageModels" :key="model">
                {{ model }}
              </MetaChip>
            </div>
            <p class="mt-3 text-xs leading-5 text-muted-foreground">
              保留渠道包含 ChatGPT（对外生图模型可在「系统设置 → ChatGPT」中配置，当前
              <code class="font-mono text-foreground">{{ primaryEditModel }}</code>，网关按账号能力与 API 密钥授权自动分流 Web / Codex 线路，支持文生图与参考图编辑）、Vivify（<code class="font-mono text-foreground">vivify-*</code>，仅文生图）与 igly（<code class="font-mono text-foreground">igly-*</code>，仅文生图）。
            </p>
          </InfoCard>

          <section class="space-y-2">
            <p class="text-sm font-semibold">1. 查询模型列表（GET /v1/models）</p>
            <CodeBlock :content="modelsListExample" />
          </section>

          <section class="space-y-2">
            <p class="text-sm font-semibold">2. 文生图（POST /v1/images/generations）</p>
            <CodeBlock :content="imageGenerationExample" />
          </section>

          <section class="space-y-2">
            <p class="text-sm font-semibold">3. 参考图编辑（POST /v1/images/edits）</p>
            <CodeBlock :content="imageEditExample" />
            <p class="mt-2 text-xs text-muted-foreground">
              支持 multipart/form-data 上传参考图（<code class="font-mono text-foreground">image</code>）与可选蒙版（<code class="font-mono text-foreground">mask</code>）；当模型归属渠道不支持编辑能力（如 Vivify、igly）时，网关将直接返回明确的不支持错误，绝不静默降级为文生图。
            </p>
          </section>
        </div>

        <div v-else-if="activeTab === 'ops'" class="grid gap-4 lg:grid-cols-2">
          <InfoCard
            v-for="section in operationSections"
            :key="section.title"
            tag="article"
            :title="section.title"
            density="roomy"
          >
            <ul class="space-y-2 text-xs leading-6 text-muted-foreground">
              <li v-for="item in section.items" :key="item">{{ item }}</li>
            </ul>
          </InfoCard>
        </div>

        <div v-else class="space-y-4">
          <InfoCard title="动作风险等级" density="roomy">
            <div class="grid gap-3">
              <div
                v-for="risk in riskRows"
                :key="risk.level"
                class="flex flex-wrap items-start justify-between gap-3 rounded-sm border border-border bg-muted/20 px-4 py-3"
              >
                <div>
                  <p class="text-xs font-semibold text-foreground">{{ risk.level }}</p>
                  <p class="mt-1 text-xs leading-5 text-muted-foreground">{{ risk.description }}</p>
                </div>
                <MetaChip>{{ risk.policy }}</MetaChip>
              </div>
            </div>
          </InfoCard>

          <InfoCard title="调用幂等与人工核验边界" density="roomy">
            <ul class="space-y-2 text-xs leading-6 text-muted-foreground">
              <li v-for="item in safetyNotes" :key="item">{{ item }}</li>
            </ul>
          </InfoCard>
        </div>
      </div>
    </PagePanel>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import CodeBlock from '@/components/ai/CodeBlock.vue'
import ConsoleSegmentedTabs from '@/components/ai/ConsoleSegmentedTabs.vue'
import InfoCard from '@/components/ai/InfoCard.vue'
import MetaChip from '@/components/ai/MetaChip.vue'
import PagePanel from '@/components/ai/PagePanel.vue'
import PanelHeader from '@/components/ai/PanelHeader.vue'
import { useSettingsStore } from '@/stores/settings'
import { useModelCatalog } from '@/composables/useModelCatalog'

const activeTab = ref('api')
const settingsStore = useSettingsStore()
const {
  catalogLines,
  imageModels,
  loadModelCatalog,
} = useModelCatalog(() => settingsStore.settings)

const tabs = [
  { value: 'api', label: '接口说明' },
  { value: 'ops', label: '运维边界' },
  { value: 'risk', label: '风险与幂等' },
]

const serviceOrigin = computed(() => {
  const configuredBase = String(settingsStore.settings?.basic?.base_url || '').trim()
  if (configuredBase) return configuredBase.replace(/\/+$/, '')
  const envApi = String(import.meta.env.VITE_API_URL || '').trim()
  if (/^https?:\/\//i.test(envApi)) return envApi.replace(/\/+$/, '')
  return (typeof window !== 'undefined' ? window.location.origin : 'http://localhost:7860').replace(/\/+$/, '')
})

const primaryImageModel = computed(() => (
  imageModels.value[0]
  || String(settingsStore.settings?.image_model_name || '').trim()
  || 'gpt-image-2.6'
))

const primaryEditModel = computed(() => {
  const chatGptLineModel = catalogLines.value
    .find((line) => line.channel_id === 'chatgpt' && line.supports_edit && line.models.length > 0)
    ?.models[0]
  return chatGptLineModel
    || String(settingsStore.settings?.image_model_name || '').trim()
    || 'gpt-image-2.6'
})

const modelsListExample = computed(() => `curl -X GET "${serviceOrigin.value}/v1/models" \\
  -H "Authorization: Bearer <YOUR_API_KEY>"`)

const imageGenerationExample = computed(() => `curl -X POST "${serviceOrigin.value}/v1/images/generations" \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer <YOUR_API_KEY>" \\
  -d '{
    "model": "${primaryImageModel.value}",
    "prompt": "minimal bauhaus poster, warm cream paper, deep blue and red geometric blocks",
    "n": 1,
    "size": "1024x1024",
    "response_format": "url"
  }'`)

const imageEditExample = computed(() => `curl -X POST "${serviceOrigin.value}/v1/images/edits" \\
  -H "Authorization: Bearer <YOUR_API_KEY>" \\
  -F "model=${primaryEditModel.value}" \\
  -F "prompt=保留构图主体，调整为柔和自然光影" \\
  -F "response_format=url" \\
  -F "image=@reference.png"`)

const operationSections = [
  {
    title: '账号池与三渠道导入',
    items: [
      '仅保留 ChatGPT（Web / Codex 双线路）、Vivify 与 igly 三个图片上游渠道，不再包含任何自动注册补号逻辑。',
      'ChatGPT 支持 Access Token、Refresh Token 及本地会话 JSON 导入；Vivify 与 igly 支持 Session Token 或 Cookie 导入与原地更新。',
      '管理台支持按渠道或全池执行 POST /api/accounts/probe 探活刷新额度，区分已知正余额、已确认零值、未知与待确认状态。',
    ],
  },
  {
    title: 'API 密钥与渠道/线路授权',
    items: [
      '可在侧栏「API 密钥」（/keys）创建多个无角色独立密钥，支持按密钥限制可用渠道范围、ChatGPT 线路（自动分流 / 仅 Web / 仅 Codex）及单密钥 IPv4/IPv6/CIDR 黑白名单，并与「系统设置 → 访问控制」（/settings/security）中的全局 IP 名单与可信反向代理配合生效。',
      '完整明文密钥仅在创建或轮换成功当下展示一次，持久层仅保存哈希与脱敏前缀，列表随时可查独立调用统计。',
      '轮换密钥会使旧密钥立即失效，同时保留密钥 ID、名称、渠道与线路授权范围及历史调用计数。',
    ],
  },
  {
    title: '单图检测与图库受控访问',
    items: [
      '「单图检测」工作台直接使用当前管理员会话发起单张生图或编辑检测（固定 N = 1），需先确认额度消耗提示。',
      '图库静态资源 /images/* 与 /image-thumbnails/* 均受鉴权保护，未携带有效管理员会话或合法 API 密钥的匿名请求将被拒绝。',
      '支持本地受控目录（data/images）与多节点 WebDAV 私有存储，本地原图、WebDAV 远端原图与缩略图缓存遵循独立保留策略，始终经网关鉴权读取。',
    ],
  },
  {
    title: '代理与备份恢复',
    items: [
      '账号代理为空时优先继承所属账号组代理，再回退全局默认代理；配置 direct 表示强制直连。',
      '数据备份采用 jovemage-v3 跨库应用层逻辑备份格式，支持 SQLite / MySQL / PostgreSQL 跨库恢复、可选打包本地原图与 age 独立密码流式加密，支持空白实例导入及带维护模式锁定与安全快照自动回滚的原地覆盖恢复。',
    ],
  },
]

const riskRows = [
  {
    level: 'R0 只读巡检',
    description: '读取概览统计、渠道状态、账号列表、模型目录、日志与图库分页。',
    policy: '无上游消耗',
  },
  {
    level: 'R1 本地配置变更',
    description: '更新渠道开关、超时重试参数、签发/启停/轮换 API 密钥、管理代理组。',
    policy: '即时生效',
  },
  {
    level: 'R2 真实上游交互',
    description: '单图检测台出图、已有账号授权续期（refresh）与账号池额度探活（probe）。',
    policy: '需显式确认',
  },
  {
    level: 'R3 破坏性清理',
    description: '删除账号、撤销删除 API 密钥、删除历史日志或清理图库图片。',
    policy: '二次确认',
  },
]

const safetyNotes = [
  '请求方可通过 Idempotency-Key 请求头声明生图/编辑幂等键：相同请求指纹将复用既有任务，不同请求体复用同一幂等键返回 409 Conflict。',
  '当上游请求已发出但在结果落定前发生网络断连或超时，系统会将该执行置为「待人工核验（pending_verification）」并禁止盲目自动重放，避免重复扣减额度。',
  '管理员可在「单图检测」底部的「待人工核验任务」面板查看挂起记录，核实后执行「确认失败」或「释放重试」。',
]

onMounted(async () => {
  if (!settingsStore.settings && !settingsStore.isLoading) {
    await settingsStore.loadSettings()
  }
  await loadModelCatalog()
})
</script>

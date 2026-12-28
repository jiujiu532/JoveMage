<template>
  <div class="space-y-4">
    <PagePanel class="tasks-control-panel">
      <MetricStrip
        :items="metricItems"
        columns-class="grid-cols-2 md:grid-cols-3 xl:grid-cols-6"
        density="compact"
      />

      <FilterToolbar class="tasks-toolbar">
        <div class="tasks-id-search">
          <Input
            :model-value="taskIdDraft"
            type="text"
            placeholder="精确任务号（仅本次查询，不写入 URL）"
            block
            @update:model-value="handleTaskIdDraftChange"
            @keydown.enter.prevent="applyTaskIdFilter"
          />
          <Button size="sm" variant="outline" :disabled="isFetching" @click="applyTaskIdFilter">
            查任务
          </Button>
          <Button
            v-if="appliedTaskId || taskIdDraft"
            size="sm"
            variant="ghost"
            :disabled="isFetching"
            @click="clearTaskIdFilter"
          >
            清任务号
          </Button>
        </div>

        <DateRangeInputs
          :start="filters.startDate"
          :end="filters.endDate"
          class="tasks-date-pair"
          input-root-class="tasks-date-input"
          @update:start="handleStartDateChange"
          @update:end="handleEndDateChange"
        />

        <div class="tasks-filter-select">
          <GroupedSelectMenu
            :model-value="filters.status"
            :options="statusFilterOptions"
            selected-indicator="none"
            aria-label="任务状态筛选"
            @update:model-value="handleStatusChange"
          />
        </div>

        <div class="tasks-filter-select">
          <GroupedSelectMenu
            :model-value="filters.channel"
            :options="channelFilterOptions"
            selected-indicator="none"
            aria-label="渠道筛选"
            @update:model-value="handleChannelChange"
          />
        </div>

        <Button
          size="sm"
          variant="ghost"
          :disabled="activeFilterCount === 0"
          @click="resetAllFilters"
        >
          重置
        </Button>
      </FilterToolbar>

      <p v-if="taskIdValidationError" class="text-xs text-rose-600">
        {{ taskIdValidationError }}
      </p>
      <p v-else-if="appliedTaskId" class="text-xs text-muted-foreground">
        当前精确查询任务号：<code class="font-mono text-foreground">{{ appliedTaskId }}</code>（仅驻留页面内存，刷新或后退将自动清除）。
      </p>
    </PagePanel>

    <PagePanel v-if="isFetching && tasks.length === 0">
      <PageLoadingState
        title="正在加载图片任务"
        description="正在读取任务执行状态、计量状态与副本摘要..."
        compact
        dashed
      />
    </PagePanel>

    <PagePanel v-else flush>
      <div v-if="!isFetching && tasks.length === 0" class="p-4">
        <EmptyState
          plain
          :title="loadError ? '图片任务加载失败' : '暂无图片任务'"
          :description="loadError || '换个筛选条件或刷新后再看。'"
        />
      </div>

      <template v-else>
        <div
          v-if="loadError"
          class="mx-4 mt-4 flex flex-wrap items-center justify-between gap-2 rounded-sm border border-[var(--bauhaus-red)] bg-[hsl(var(--tone-error-bg))] px-3 py-2 text-xs text-foreground"
          role="alert"
        >
          <span>刷新图片任务失败（{{ loadError }}），下方仍为上次读取快照。</span>
          <Button size="xs" variant="outline" :disabled="isFetching" @click="refresh">
            重新加载
          </Button>
        </div>

        <div class="tasks-desktop-table">
          <TableShell>
            <table class="tasks-table w-full min-w-[1160px] table-fixed text-left">
              <colgroup>
                <col class="w-40" />
                <col class="w-48" />
                <col class="w-44" />
                <col class="w-32" />
                <col class="w-20" />
                <col class="w-36" />
                <col class="w-28" />
                <col class="w-36" />
                <col class="w-24" />
              </colgroup>
              <thead>
                <tr>
                  <th class="py-3 pl-4 pr-4">时间 / 耗时</th>
                  <th class="py-3 pr-4">任务号 / 操作</th>
                  <th class="py-3 pr-4">渠道 / 线路 / 模型</th>
                  <th class="py-3 pr-4">来源</th>
                  <th class="py-3 pr-4 table-num">张数</th>
                  <th class="py-3 pr-4">生成状态</th>
                  <th class="py-3 pr-4">计量状态</th>
                  <th class="py-3 pr-4">存储副本摘要</th>
                  <th class="py-3 pr-4 text-right">操作</th>
                </tr>
              </thead>
              <tbody class="text-sm text-foreground">
                <tr
                  v-for="item in tasks"
                  :key="item.task_id"
                  class="cursor-pointer border-t border-border transition-colors hover:bg-muted/30"
                  @click="handleRowClick(item.task_id)"
                >
                  <td class="py-3.5 pl-4 pr-4 align-middle">
                    <p class="cell-mono whitespace-nowrap text-xs">{{ formatTaskTimestamp(item.created_at) }}</p>
                    <p class="mt-0.5 font-mono text-[11px] text-muted-foreground">
                      {{ formatTaskElapsed(item.elapsed_ms) }}
                    </p>
                  </td>

                  <td class="py-3.5 pr-4 align-middle">
                    <p class="cell-mono truncate text-xs font-semibold" :title="item.task_id">
                      {{ item.task_id }}
                    </p>
                    <div class="mt-1 flex items-center gap-1.5">
                      <MetaChip size="xs" tone="muted">{{ operationLabel(item.operation) }}</MetaChip>
                    </div>
                  </td>

                  <td class="py-3.5 pr-4 align-middle">
                    <div class="flex flex-wrap items-center gap-1.5">
                      <ChannelBadge :channel="item.channel_id" size="xs" force />
                      <MetaChip v-if="item.line_id" size="xs" tone="muted">{{ item.line_id }}</MetaChip>
                    </div>
                    <p class="mt-1 truncate font-mono text-xs text-muted-foreground" :title="item.model">
                      {{ item.model || '-' }}
                    </p>
                  </td>

                  <td class="py-3.5 pr-4 align-middle">
                    <p class="text-xs font-medium text-foreground">{{ callerKindLabel(item.caller_kind) }}</p>
                    <p class="mt-0.5 truncate text-[11px] text-muted-foreground" :title="item.caller_label">
                      {{ item.caller_label || '-' }}
                    </p>
                  </td>

                  <td class="py-3.5 pr-4 align-middle">
                    <span class="cell-mono text-xs font-semibold">
                      {{ item.succeeded_count }} / {{ item.requested_count }}
                    </span>
                  </td>

                  <td class="py-3.5 pr-4 align-middle">
                    <div class="flex flex-col items-start gap-1">
                      <StateBadge
                        :tone="generationStateMeta(item.generation_state || item.status).tone"
                        size="xs"
                        shape="rounded"
                        :bordered="false"
                      >
                        {{ generationStateMeta(item.generation_state || item.status).label }}
                      </StateBadge>
                      <span
                        v-if="showRecoverySubLabel(item)"
                        class="text-[11px] text-muted-foreground"
                        :title="recoveryReasonLabel(item.recovery_reason_code)"
                      >
                        {{ recoveryStateMeta(item.recovery_state).label }}
                      </span>
                    </div>
                  </td>

                  <td class="py-3.5 pr-4 align-middle">
                    <StateBadge
                      :tone="settlementStateMeta(item.settlement_state).tone"
                      size="xs"
                      shape="rounded"
                      :bordered="false"
                    >
                      {{ settlementStateMeta(item.settlement_state).label }}
                    </StateBadge>
                  </td>

                  <td class="py-3.5 pr-4 align-middle">
                    <StateBadge
                      :tone="storageSummaryMeta(item.storage_summary).tone"
                      size="xs"
                      shape="rounded"
                      :bordered="false"
                    >
                      {{ storageSummaryMeta(item.storage_summary).label }}
                    </StateBadge>
                  </td>

                  <td class="py-3.5 pr-4 text-right align-middle" @click.stop>
                    <Button size="xs" variant="outline" @click="emit('open-task', item.task_id)">
                      详情
                    </Button>
                  </td>
                </tr>
              </tbody>
            </table>

            <template #footer>
              <ListPagination
                :page="currentPage"
                :page-size="pageSize"
                :total-count="totalCount"
                :page-size-options="imageTasksPageSizeOptions"
                unit="条任务"
                :disabled="isFetching"
                @update:page="handlePageChange"
                @update:page-size="handlePageSizeChange"
              />
            </template>
          </TableShell>
        </div>

        <!-- 移动端卡片视图（不加载图片字节） -->
        <div class="tasks-mobile-cards">
          <div class="space-y-2.5 p-3">
            <article
              v-for="item in tasks"
              :key="`m-${item.task_id}`"
              tabindex="0"
              role="button"
              class="cursor-pointer rounded-sm border border-border bg-card p-3 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--bauhaus-blue)]"
              @click="handleRowClick(item.task_id)"
              @keydown.enter.prevent="emit('open-task', item.task_id)"
              @keydown.space.prevent="emit('open-task', item.task_id)"
            >
              <div class="flex items-start justify-between gap-2">
                <div class="min-w-0">
                  <p class="truncate font-mono text-xs font-bold text-foreground">{{ item.task_id }}</p>
                  <p class="mt-0.5 text-[11px] text-muted-foreground">
                    {{ formatTaskTimestamp(item.created_at) }} · {{ formatTaskElapsed(item.elapsed_ms) }}
                  </p>
                </div>
                <Button size="xs" variant="outline" @click.stop="emit('open-task', item.task_id)">
                  详情
                </Button>
              </div>

              <div class="mt-2 flex flex-wrap items-center gap-1.5">
                <ChannelBadge :channel="item.channel_id" size="xs" force />
                <MetaChip v-if="item.line_id" size="xs" tone="muted">{{ item.line_id }}</MetaChip>
                <MetaChip size="xs">{{ operationLabel(item.operation) }}</MetaChip>
                <MetaChip size="xs" tone="muted">{{ item.model }}</MetaChip>
                <MetaChip size="xs" tone="muted">{{ item.succeeded_count }}/{{ item.requested_count }} 张</MetaChip>
              </div>

              <div class="mt-2.5 flex flex-wrap items-center gap-1.5">
                <StateBadge
                  :tone="generationStateMeta(item.generation_state || item.status).tone"
                  size="xs"
                  shape="rounded"
                  :bordered="false"
                >
                  {{ generationStateMeta(item.generation_state || item.status).label }}
                </StateBadge>
                <StateBadge
                  :tone="settlementStateMeta(item.settlement_state).tone"
                  size="xs"
                  shape="rounded"
                  :bordered="false"
                >
                  {{ settlementStateMeta(item.settlement_state).label }}
                </StateBadge>
                <StateBadge
                  :tone="storageSummaryMeta(item.storage_summary).tone"
                  size="xs"
                  shape="rounded"
                  :bordered="false"
                >
                  {{ storageSummaryMeta(item.storage_summary).label }}
                </StateBadge>
              </div>
            </article>
          </div>
          <div class="border-t border-border px-3 py-2">
            <ListPagination
              :page="currentPage"
              :page-size="pageSize"
              :total-count="totalCount"
              :page-size-options="imageTasksPageSizeOptions"
              unit="条任务"
              :disabled="isFetching"
              @update:page="handlePageChange"
              @update:page-size="handlePageSizeChange"
            />
          </div>
        </div>
      </template>
    </PagePanel>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useRoute, useRouter, type RouteLocationNormalizedLoaded, type Router } from 'vue-router'
import { Button, EmptyState, Input } from 'nanocat-ui'
import {
  callerKindLabel,
  formatTaskElapsed,
  formatTaskTimestamp,
  generationStateMeta,
  imageTasksApi,
  operationLabel,
  recoveryReasonLabel,
  recoveryStateMeta,
  settlementStateMeta,
  storageSummaryMeta,
  type ImageTaskListItem,
} from '@/api/imageTasks'
import ChannelBadge from '@/components/ai/ChannelBadge.vue'
import DateRangeInputs from '@/components/ai/DateRangeInputs.vue'
import FilterToolbar from '@/components/ai/FilterToolbar.vue'
import ListPagination from '@/components/ai/ListPagination.vue'
import MetaChip from '@/components/ai/MetaChip.vue'
import MetricStrip from '@/components/ai/MetricStrip.vue'
import PageLoadingState from '@/components/ai/PageLoadingState.vue'
import PagePanel from '@/components/ai/PagePanel.vue'
import StateBadge from '@/components/ai/StateBadge.vue'
import TableShell from '@/components/ai/TableShell.vue'
import GroupedSelectMenu from '@/components/ui/GroupedSelectMenu.vue'
import {
  createLatestRequestGuard,
  isRequestCanceledError,
  useListRouteState,
  type UseListRouteStateReturn,
} from '@/composables/useListRouteState'
import { useToast } from '@/composables/useToast'
import { onForcedSessionCleanup } from '@/composables/useUnsavedGuard'
import {
  buildChannelFilterOptions,
  channelShortName,
  getChannel,
  useChannelRegistry,
} from '@/config/channels'
import { isValidOpsTaskId } from '@/lib/opsHandoff'
import {
  IMAGE_TASK_STATUS_VALUES,
  isValidCalendarDate,
  LIST_PAGE_SIZE_OPTIONS,
  type ChannelFilterValue,
  type ImageTaskStatusFilter,
} from '@/router/query'

const emit = defineEmits<{
  (e: 'open-task', taskId: string): void
  (e: 'loading-change', loading: boolean): void
}>()

const route = useRoute()
const router = useRouter()
const toast = useToast()

const requestGuard = createLatestRequestGuard()
const tasks = ref<ImageTaskListItem[]>([])
const totalCount = ref(0)
const currentPage = ref(1)
const pageSize = ref<number>(20)
const asOf = ref('')
const isFetching = ref(false)
const loadError = ref('')

const imageTasksPageSizeOptions = [...LIST_PAGE_SIZE_OPTIONS.imageTasks]

const filters = reactive({
  channel: 'all' as ChannelFilterValue,
  status: 'all' as ImageTaskStatusFilter,
  startDate: '',
  endDate: '',
})

/** 精确任务号仅驻留页面内存，严禁写入 URL query / history.state / localStorage */
const taskIdDraft = ref('')
const appliedTaskId = ref('')
const taskIdValidationError = ref('')

const channelRegistry = useChannelRegistry()
const channelFilterOptions = computed(() => {
  void channelRegistry.value
  const options = buildChannelFilterOptions({ allLabel: '全部渠道' })
  if (filters.channel !== 'all' && !options.some((item) => item.value === filters.channel)) {
    const descriptor = getChannel(filters.channel)
    if (descriptor) {
      options.push({ label: channelShortName(descriptor), value: descriptor.id })
    }
  }
  return options
})

const statusFilterOptions = [
  { label: '全部状态', value: 'all' },
  { label: '提交中 (submitting)', value: 'submitting' },
  { label: '结果待核验 (pending_verification)', value: 'pending_verification' },
  { label: '已保存待结算 (result_saved)', value: 'result_saved' },
  { label: '生成成功 (succeeded)', value: 'succeeded' },
  { label: '明确失败 (failed)', value: 'failed' },
]

const pageStatusCounts = computed(() => {
  let succeeded = 0
  let pending = 0
  let saved = 0
  let failed = 0
  for (const item of tasks.value) {
    const st = String(item.status || '').toLowerCase()
    if (st === 'succeeded') succeeded += 1
    else if (st === 'pending_verification') pending += 1
    else if (st === 'result_saved') saved += 1
    else if (st === 'failed') failed += 1
  }
  return { succeeded, pending, saved, failed }
})

const metricItems = computed(() => [
  { key: 'total', label: '任务总数', value: totalCount.value, class: 'text-foreground' },
  { key: 'succeeded', label: '本页成功', value: pageStatusCounts.value.succeeded, class: 'text-emerald-600' },
  { key: 'pending', label: '本页待核验', value: pageStatusCounts.value.pending, class: 'text-amber-600' },
  { key: 'saved', label: '本页待结算', value: pageStatusCounts.value.saved, class: 'text-cyan-600' },
  { key: 'failed', label: '本页失败', value: pageStatusCounts.value.failed, class: 'text-rose-600' },
  {
    key: 'as-of',
    label: '快照时间',
    value: asOf.value ? formatTaskTimestamp(asOf.value).slice(11) || '-' : '-',
    class: 'text-foreground',
  },
])

const activeFilterCount = computed(() => [
  filters.channel !== 'all' ? filters.channel : '',
  filters.status !== 'all' ? filters.status : '',
  filters.startDate,
  filters.endDate,
  appliedTaskId.value,
].filter(Boolean).length)

function showRecoverySubLabel(item: ImageTaskListItem): boolean {
  const rec = String(item.recovery_state || '').toLowerCase()
  return Boolean(rec && rec !== 'none')
}

function handleRowClick(taskId: string) {
  if (typeof window !== 'undefined' && typeof window.getSelection === 'function') {
    const selectedText = window.getSelection()?.toString()?.trim()
    if (selectedText) return
  }
  emit('open-task', taskId)
}

function firstStringValue(value: string | string[] | null | undefined): string {
  if (Array.isArray(value)) return String(value[0] ?? '').trim()
  return String(value ?? '').trim()
}

function normalizeChannel(value: string | string[] | null | undefined): ChannelFilterValue {
  const lower = firstStringValue(value).toLowerCase()
  if (lower === 'chatgpt' || lower === 'vivify' || lower === 'igly') return lower
  return 'all'
}

function normalizeStatus(value: string | string[] | null | undefined): ImageTaskStatusFilter {
  const lower = firstStringValue(value).toLowerCase()
  if ((IMAGE_TASK_STATUS_VALUES as readonly string[]).includes(lower)) {
    return lower as ImageTaskStatusFilter
  }
  return 'all'
}

/**
 * 轻量适配层：将路由名 `'logs-tasks'` 映射为 `useListRouteState` 的策略名 `'imageTasks'`，
 * 复用意图一致的 URL 规范化、前进后退恢复与越界回正，无需修改共享 composable。
 */
const imageTasksRoute = reactive({
  name: computed(() => (route.name === 'logs-tasks' ? 'imageTasks' : route.name)),
  path: computed(() => route.path),
  fullPath: computed(() => route.fullPath),
  query: computed(() => route.query),
  params: computed(() => route.params),
  hash: computed(() => route.hash),
  meta: computed(() => route.meta),
  matched: computed(() => route.matched),
  redirectedFrom: computed(() => route.redirectedFrom),
}) as unknown as RouteLocationNormalizedLoaded

const imageTasksRouter = new Proxy(router, {
  get(target, prop) {
    if (prop === 'push') {
      return (to: Parameters<Router['push']>[0]) => {
        if (to && typeof to === 'object' && 'name' in to && to.name === 'imageTasks') {
          return target.push({ ...to, name: 'logs-tasks' })
        }
        return target.push(to)
      }
    }
    if (prop === 'replace') {
      return (to: Parameters<Router['replace']>[0]) => {
        if (to && typeof to === 'object' && 'name' in to && to.name === 'imageTasks') {
          return target.replace({ ...to, name: 'logs-tasks' })
        }
        return target.replace(to)
      }
    }
    const val = Reflect.get(target, prop)
    return typeof val === 'function' ? val.bind(target) : val
  },
})

let routeState!: UseListRouteStateReturn<'imageTasks'>

async function fetchTasks(options?: { clearOnError?: boolean }) {
  const handle = requestGuard.begin()
  isFetching.value = true
  loadError.value = ''
  try {
    const res = await imageTasksApi.listImageTasks(
      {
        channel: filters.channel !== 'all' ? filters.channel : undefined,
        status: filters.status !== 'all' ? filters.status : undefined,
        start_date: filters.startDate || undefined,
        end_date: filters.endDate || undefined,
        task_id: appliedTaskId.value || undefined,
        page: currentPage.value,
        page_size: pageSize.value,
      },
      { signal: handle.signal },
    )
    if (!handle.isCurrent()) return

    const reconcile = await routeState.reconcileTotal(res.total, {
      serverReturnedPage: res.total === 0 ? 1 : res.page,
    })
    if (!handle.isCurrent()) return
    if (reconcile.corrected) {
      currentPage.value = reconcile.targetPage
      if (reconcile.needsRefetch) {
        await fetchTasks(options)
        return
      }
    }

    tasks.value = res.items
    totalCount.value = res.total
    currentPage.value = res.page
    pageSize.value = res.page_size
    asOf.value = res.as_of
  } catch (err: any) {
    if (!handle.isCurrent() || handle.signal.aborted || isRequestCanceledError(err)) {
      return
    }
    if (options?.clearOnError) {
      tasks.value = []
      totalCount.value = 0
    }
    loadError.value = err?.message || '图片任务加载失败'
    toast.error(loadError.value)
  } finally {
    if (handle.isCurrent()) {
      isFetching.value = false
    }
  }
}

routeState = useListRouteState({
  policy: 'imageTasks',
  route: imageTasksRoute,
  router: imageTasksRouter,
  onChange: async (nextState, meta) => {
    if (meta.source === 'pop') {
      taskIdDraft.value = ''
      appliedTaskId.value = ''
      taskIdValidationError.value = ''
    }
    filters.channel = nextState.channel
    filters.status = nextState.status
    filters.startDate = nextState.startDate
    filters.endDate = nextState.endDate
    currentPage.value = nextState.page
    pageSize.value = nextState.pageSize
    await fetchTasks({
      clearOnError: meta.filtersChanged || meta.pageChanged || meta.pageSizeChanged,
    })
  },
})

function handleChannelChange(value: string | string[]) {
  const next = normalizeChannel(value)
  if (filters.channel === next) return
  void routeState.setFilters({ channel: next })
}

function handleStatusChange(value: string | string[]) {
  const next = normalizeStatus(value)
  if (filters.status === next) return
  void routeState.setFilters({ status: next })
}

function handleStartDateChange(value: string) {
  const nextStart = String(value || '').trim()
  if (nextStart && !isValidCalendarDate(nextStart)) return
  if (nextStart === filters.startDate) return
  const nextEnd = nextStart && filters.endDate && nextStart > filters.endDate ? '' : filters.endDate
  void routeState.setFilters({ startDate: nextStart, endDate: nextEnd })
}

function handleEndDateChange(value: string) {
  const nextEnd = String(value || '').trim()
  if (nextEnd && !isValidCalendarDate(nextEnd)) return
  if (nextEnd === filters.endDate) return
  const nextStart = nextEnd && filters.startDate && filters.startDate > nextEnd ? '' : filters.startDate
  void routeState.setFilters({ startDate: nextStart, endDate: nextEnd })
}

function handleTaskIdDraftChange(value: string | number) {
  taskIdDraft.value = String(value ?? '')
  taskIdValidationError.value = ''
}

async function applyTaskIdFilter() {
  const trimmed = taskIdDraft.value.trim()
  if (!trimmed) {
    if (!appliedTaskId.value) return
    appliedTaskId.value = ''
    taskIdValidationError.value = ''
    if (currentPage.value > 1) {
      await routeState.setPage(1)
      return
    }
    await fetchTasks({ clearOnError: true })
    return
  }
  if (!isValidOpsTaskId(trimmed)) {
    taskIdValidationError.value = '任务号仅允许 1–128 位字母、数字与 _ . : -，不允许斜杠、空格或转义符。'
    return
  }
  taskIdValidationError.value = ''
  appliedTaskId.value = trimmed
  if (currentPage.value > 1) {
    await routeState.setPage(1)
    return
  }
  await fetchTasks({ clearOnError: true })
}

async function clearTaskIdFilter() {
  taskIdDraft.value = ''
  taskIdValidationError.value = ''
  if (!appliedTaskId.value) return
  appliedTaskId.value = ''
  if (currentPage.value > 1) {
    await routeState.setPage(1)
    return
  }
  await fetchTasks({ clearOnError: true })
}

async function resetAllFilters() {
  const hadTaskId = Boolean(appliedTaskId.value || taskIdDraft.value)
  taskIdDraft.value = ''
  appliedTaskId.value = ''
  taskIdValidationError.value = ''
  const navigated = await routeState.resetFilters()
  if (!navigated && hadTaskId) {
    await fetchTasks({ clearOnError: true })
  }
}

function handlePageChange(nextPage: number) {
  void routeState.setPage(nextPage)
}

function handlePageSizeChange(nextSize: number) {
  void routeState.setPageSize(nextSize)
}

async function refresh() {
  await fetchTasks()
}

watch(isFetching, (val) => {
  emit('loading-change', val)
}, { immediate: true })

const removeForcedCleanup = onForcedSessionCleanup(() => {
  requestGuard.cancel()
  isFetching.value = false
  taskIdDraft.value = ''
  appliedTaskId.value = ''
})

onBeforeUnmount(() => {
  removeForcedCleanup()
  requestGuard.cancel()
  emit('loading-change', false)
})

defineExpose({
  refresh,
})
</script>

<style scoped>
.tasks-control-panel {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.tasks-id-search {
  display: flex;
  flex: 1 1 20rem;
  min-width: min(100%, 16rem);
  align-items: center;
  gap: 6px;
}

.tasks-date-pair {
  --date-range-flex: 0 0 auto;
  --date-range-min-width: 0;
  --date-range-input-min-width: 9rem;
}

.tasks-filter-select {
  flex: 0 0 auto;
}

.tasks-mobile-cards {
  display: none;
}

.tasks-table .cell-mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", "Courier New", monospace;
  font-variant-numeric: tabular-nums;
  letter-spacing: -0.01em;
}

@media (max-width: 640px) {
  .tasks-desktop-table {
    display: none;
  }

  .tasks-mobile-cards {
    display: block;
  }

  .tasks-id-search {
    flex: 1 1 100%;
    width: 100%;
  }

  .tasks-date-pair {
    width: 100%;
    --date-range-input-min-width: 0;
  }

  .tasks-filter-select {
    flex: 1 1 calc(50% - 4px);
    min-width: 0;
  }
}
</style>

<template>
  <div class="space-y-5">
    <PageLoadingState
      v-if="!dashboardDataReady"
      title="正在加载概览"
      description="读取最新账号、调用趋势和模型统计。"
    />

    <template v-else>
    <!-- 号池采样元信息栏：展示 accounts_as_of，并提供独立刷新入口 -->
    <section class="dashboard-summary-bar" aria-label="号池采样状态">
      <div class="dashboard-summary-bar__meta">
        <span v-if="!accountsSummaryState.error && formattedAccountsAsOf" class="dashboard-summary-bar__time">
          号池采样时间：{{ formattedAccountsAsOf }}
        </span>
        <span v-else-if="accountsSummaryState.error" class="dashboard-summary-bar__time dashboard-summary-bar__time--error">
          号池汇总读取失败
        </span>
        <span class="dashboard-summary-bar__hint">
          点击统计数字进入对应有效状态筛选（账号「待验证」计入限流，区别于图片任务「待核验」）
        </span>
      </div>
      <button
        type="button"
        class="dashboard-summary-bar__btn"
        :disabled="accountsSummaryState.loading"
        @click="handleRetryAccountsSummary"
      >
        <Icon icon="lucide:refresh-cw" class="h-3.5 w-3.5" :class="{ 'animate-spin': accountsSummaryState.loading }" />
        <span>{{ accountsSummaryState.loading ? '刷新中...' : '刷新号池统计' }}</span>
      </button>
    </section>

    <!-- 账号汇总失败态：绝不以 0 值假装号池健康 -->
    <section
      v-if="accountsSummaryState.error"
      class="dashboard-summary-error"
      role="alert"
      data-testid="accounts-summary-error"
    >
      <div class="dashboard-summary-error__body">
        <span class="dashboard-summary-error__icon" aria-hidden="true">
          <Icon icon="lucide:alert-triangle" class="h-5 w-5" />
        </span>
        <div class="min-w-0 flex-1">
          <p class="dashboard-summary-error__title">账号池汇总读取失败</p>
          <p class="dashboard-summary-error__desc">
            {{ accountsSummaryState.errorMessage || '无法读取最新账号有效状态与额度汇总，当前不展示 0 值以避免误判号池健康。' }}
          </p>
        </div>
        <button
          type="button"
          class="dashboard-summary-error__retry"
          :disabled="accountsSummaryState.loading"
          @click="handleRetryAccountsSummary"
        >
          {{ accountsSummaryState.loading ? '重试中...' : '重试读取' }}
        </button>
      </div>
    </section>

    <template v-else>
    <section class="dashboard-metric-grid">
      <RouterLink
        v-for="stat in metricCards"
        :key="stat.key"
        :to="stat.target"
        class="dashboard-metric-card dashboard-metric-card--link"
        :class="`dashboard-metric-card--${stat.tone}`"
        :aria-label="`查看${stat.label}：${stat.value}`"
      >
        <div class="dashboard-metric-card__body">
          <div class="dashboard-metric-card__text">
            <p class="dashboard-metric-card__label">{{ stat.label }}</p>
            <strong class="dashboard-metric-card__value">{{ stat.value }}</strong>
            <p v-if="stat.meta" class="dashboard-metric-card__meta">{{ stat.meta }}</p>
          </div>
          <span class="dashboard-metric-card__icon" aria-hidden="true">
            <Icon :icon="stat.icon" class="dashboard-metric-card__glyph" />
          </span>
        </div>
      </RouterLink>

      <!-- 图片额度：严格按渠道单位拆分（quota=张 / credits=Credits），绝不跨单位相加 -->
      <article class="dashboard-metric-card dashboard-metric-card--blue dashboard-metric-card--quota">
        <div class="dashboard-metric-card__body">
          <div class="dashboard-metric-card__text">
            <p class="dashboard-metric-card__label">图片额度</p>
            <dl class="dashboard-quota-rows">
              <div
                v-for="row in effectiveImageQuota.rows"
                :key="row.id"
                class="dashboard-quota-row"
              >
                <dt>{{ row.label }}</dt>
                <dd>
                  <strong>{{ row.value }}</strong>
                  <span>{{ row.unit }}</span>
                </dd>
              </div>
            </dl>
            <p v-if="effectiveImageQuota.note" class="dashboard-metric-card__meta">{{ effectiveImageQuota.note }}</p>
          </div>
          <span class="dashboard-metric-card__icon" aria-hidden="true">
            <Icon icon="lucide:coins" class="dashboard-metric-card__glyph" />
          </span>
        </div>
      </article>
    </section>

    <!-- 渠道并列卡：使用同一份 /api/accounts/summary 有效状态口径，并提供点击筛选直达链接 -->
    <section
      v-if="enrichedChannelCards.length"
      class="channel-cards-grid grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3"
    >
      <div
        v-for="entry in enrichedChannelCards"
        :key="entry.descriptor.id"
        class="dashboard-channel-item"
      >
        <ChannelCard
          :descriptor="entry.descriptor"
          :secondary="entry.secondary"
        />
        <nav
          v-if="entry.links.length"
          class="dashboard-channel-drilldown"
          :aria-label="`${entry.shortName} 账号有效状态直达筛选`"
        >
          <RouterLink
            v-for="link in entry.links"
            :key="link.key"
            :to="link.target"
            class="dashboard-channel-pill"
            :class="`dashboard-channel-pill--${link.tone}`"
          >
            <span>{{ link.label }}</span>
            <strong>{{ link.countText }}</strong>
          </RouterLink>
        </nav>
      </div>
    </section>
    </template>

    <section class="grid grid-cols-1 gap-4">
      <ChartCard title="模型请求分布">
        <template #actions>
          <TimeRangeTabs v-model="timeRangeHourlyRequests" aria-label="模型请求分布时间范围" />
        </template>
        <div ref="hourlyRequestsChartRef" class="h-72 w-full px-2"></div>
      </ChartCard>
    </section>

    <section class="grid grid-cols-1 gap-4">
      <ChartCard title="调用趋势">
        <template #actions>
          <TimeRangeTabs v-model="timeRangeTrend" aria-label="调用趋势时间范围" />
        </template>
        <div ref="trendChartRef" class="h-56 w-full"></div>
      </ChartCard>
    </section>

    <section class="grid grid-cols-1 gap-4 lg:grid-cols-2">
      <ChartCard title="成功率趋势">
        <template #actions>
          <TimeRangeTabs v-model="timeRangeSuccessRate" aria-label="成功率趋势时间范围" />
        </template>
        <div ref="successRateChartRef" class="h-56 w-full"></div>
      </ChartCard>

      <ChartCard title="平均响应时间">
        <template #actions>
          <TimeRangeTabs v-model="timeRangeResponseTime" aria-label="平均响应时间范围" />
        </template>
        <div ref="responseTimeChartRef" class="h-56 w-full"></div>
      </ChartCard>
    </section>

    <section class="grid grid-cols-1 gap-4 lg:grid-cols-2">
      <ChartCard title="模型调用占比">
        <template #actions>
          <TimeRangeTabs v-model="timeRangeModel" aria-label="模型调用占比时间范围" />
        </template>
        <div ref="modelChartRef" class="h-56 w-full"></div>
      </ChartCard>

      <ChartCard title="模型使用排行">
        <template #actions>
          <TimeRangeTabs v-model="timeRangeModelRank" aria-label="模型使用排行时间范围" />
        </template>
        <div ref="modelRankChartRef" class="h-56 w-full"></div>
      </ChartCard>
    </section>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onActivated } from 'vue'
import { RouterLink } from 'vue-router'
import { Icon } from '@iconify/vue'
import { ChartCard } from 'nanocat-ui'
import ChannelCard from '@/components/ai/ChannelCard.vue'
import PageLoadingState from '@/components/ai/PageLoadingState.vue'
import TimeRangeTabs from '@/components/ai/TimeRangeTabs.vue'
import { statsApi, useAccountsSummaryState } from '@/api/stats'
import { channelShortName, type ChannelDescriptor } from '@/config/channels'
import type { AccountsStatusFilter, ChannelFilterValue } from '@/router/query'
import { buildAccountsTarget, type RouteLocationTarget } from '@/router/target'
import { useDashboardPage } from './dashboard/useDashboardPage'

defineOptions({ name: 'Dashboard' })

const {
  stats,
  imageQuota,
  channelCards,
  dashboardDataReady,
  timeRangeHourlyRequests,
  timeRangeTrend,
  timeRangeSuccessRate,
  timeRangeModel,
  timeRangeModelRank,
  timeRangeResponseTime,
  hourlyRequestsChartRef,
  trendChartRef,
  successRateChartRef,
  responseTimeChartRef,
  modelChartRef,
  modelRankChartRef,
} = useDashboardPage()

const accountsSummaryState = useAccountsSummaryState()

function formatNum(value: unknown): string {
  const num = Number(value || 0)
  if (!Number.isFinite(num)) return '0'
  return Math.max(0, Math.trunc(num)).toLocaleString('zh-CN')
}

function formatAsOf(raw: string): string {
  const text = String(raw || '').trim()
  if (!text) return ''
  const parsed = new Date(text)
  if (Number.isNaN(parsed.getTime())) return text
  const yyyy = parsed.getFullYear()
  const mm = String(parsed.getMonth() + 1).padStart(2, '0')
  const dd = String(parsed.getDate()).padStart(2, '0')
  const hh = String(parsed.getHours()).padStart(2, '0')
  const mi = String(parsed.getMinutes()).padStart(2, '0')
  const ss = String(parsed.getSeconds()).padStart(2, '0')
  return `${yyyy}-${mm}-${dd} ${hh}:${mi}:${ss}`
}

const formattedAccountsAsOf = computed(() => formatAsOf(accountsSummaryState.value.asOf))

function routeTargetForStatus(status: AccountsStatusFilter, channel: ChannelFilterValue = 'all'): RouteLocationTarget {
  return buildAccountsTarget({ channel, status, page: 1 })
}

function normalizeChannelFilter(id: string): ChannelFilterValue {
  const lower = String(id || '').trim().toLowerCase()
  if (lower === 'chatgpt' || lower === 'vivify' || lower === 'igly') {
    return lower
  }
  return 'all'
}

const metricCards = computed(() => {
  const summary = accountsSummaryState.value.summary
  const fallbackByKey = new Map(stats.value.map((item) => [item.key, item.value]))
  return [
    {
      key: 'total',
      label: '账号总数',
      value: summary ? formatNum(summary.total) : (fallbackByKey.get('total') ?? '0'),
      meta: '查看全部账号',
      icon: 'lucide:users',
      tone: 'blue',
      target: routeTargetForStatus('all'),
    },
    {
      key: 'active',
      label: '正常账号',
      value: summary ? formatNum(summary.by_status.normal) : (fallbackByKey.get('active') ?? '0'),
      meta: '当前可正常调度',
      icon: 'lucide:check-circle',
      tone: 'green',
      target: routeTargetForStatus('normal'),
    },
    {
      key: 'limited',
      label: '限流账号',
      value: summary ? formatNum(summary.by_status.limited) : (fallbackByKey.get('limited') ?? '0'),
      meta: '含冷却、积分不足与账号待验证',
      icon: 'lucide:clock',
      tone: 'yellow',
      target: routeTargetForStatus('limited'),
    },
    {
      key: 'abnormal',
      label: '异常账号',
      value: summary ? formatNum(summary.by_status.abnormal) : (fallbackByKey.get('abnormal') ?? '0'),
      meta: '鉴权失效或凭据不完整',
      icon: 'lucide:alert-circle',
      tone: 'red',
      target: routeTargetForStatus('abnormal'),
    },
    {
      key: 'disabled',
      label: '禁用账号',
      value: summary ? formatNum(summary.by_status.disabled) : (fallbackByKey.get('disabled') ?? '0'),
      meta: '已手动停用',
      icon: 'lucide:ban',
      tone: 'ink',
      target: routeTargetForStatus('disabled'),
    },
  ]
})

const effectiveImageQuota = computed(() => {
  const summary = accountsSummaryState.value.summary
  if (!summary) return imageQuota.value

  const rows: Array<{ id: string; label: string; value: string; unit: string }> = []
  for (const ch of channelCards.value) {
    const chSum = summary.by_channel[ch.id]
    if (!chSum) continue
    if (chSum.meter === 'credits') {
      rows.push({
        id: ch.id,
        label: channelShortName(ch),
        value: formatNum(chSum.credits_total ?? 0),
        unit: 'Credits',
      })
    } else {
      const q = Number(chSum.quota_total ?? 0)
      const unlimited = Number(chSum.unlimited_quota_count ?? 0)
      const value = unlimited > 0
        ? (q > 0 ? `${formatNum(q)}+∞` : '∞')
        : formatNum(q)
      rows.push({
        id: ch.id,
        label: channelShortName(ch),
        value,
        unit: '张',
      })
    }
  }

  const notes: string[] = []
  if (summary.unlimited_quota_count > 0) {
    notes.push(`含 ${formatNum(summary.unlimited_quota_count)} 个无限额`)
  }
  if (summary.unknown_quota_count > 0) {
    notes.push(`${formatNum(summary.unknown_quota_count)} 个未知额度`)
  }
  return {
    rows,
    note: notes.join(' · '),
  }
})

type ChannelDrilldownLink = {
  key: string
  label: string
  countText: string
  tone: 'neutral' | 'green' | 'yellow' | 'red' | 'ink'
  target: RouteLocationTarget
}

const enrichedChannelCards = computed(() => {
  const summary = accountsSummaryState.value.summary
  return channelCards.value.map((channel) => {
    const chSum = summary?.by_channel?.[channel.id]
    const channelFilter = normalizeChannelFilter(channel.id)
    const shortName = channelShortName(channel)

    const descriptor: ChannelDescriptor = chSum
      ? {
          ...channel,
          account_count: chSum.total,
          normal_count: chSum.by_status.normal,
          healthy_count: chSum.by_status.normal,
          ...(chSum.meter === 'credits' ? { credits_total: chSum.credits_total ?? 0 } : {}),
        }
      : { ...channel }

    const secondaryParts: string[] = []
    if (chSum) {
      if (chSum.by_status.limited > 0) secondaryParts.push(`限流 ${formatNum(chSum.by_status.limited)}`)
      if (chSum.by_status.abnormal > 0) secondaryParts.push(`异常 ${formatNum(chSum.by_status.abnormal)}`)
      if (chSum.by_status.disabled > 0) secondaryParts.push(`禁用 ${formatNum(chSum.by_status.disabled)}`)
      if (chSum.unknown_quota_count > 0) secondaryParts.push(`未知额度 ${formatNum(chSum.unknown_quota_count)}`)
    }

    const links: ChannelDrilldownLink[] = chSum && channelFilter !== 'all'
      ? [
          {
            key: 'all',
            label: '全部',
            countText: formatNum(chSum.total),
            tone: 'neutral',
            target: routeTargetForStatus('all', channelFilter),
          },
          {
            key: 'normal',
            label: '正常',
            countText: formatNum(chSum.by_status.normal),
            tone: 'green',
            target: routeTargetForStatus('normal', channelFilter),
          },
          {
            key: 'limited',
            label: '限流',
            countText: formatNum(chSum.by_status.limited),
            tone: 'yellow',
            target: routeTargetForStatus('limited', channelFilter),
          },
          {
            key: 'abnormal',
            label: '异常',
            countText: formatNum(chSum.by_status.abnormal),
            tone: 'red',
            target: routeTargetForStatus('abnormal', channelFilter),
          },
          {
            key: 'disabled',
            label: '禁用',
            countText: formatNum(chSum.by_status.disabled),
            tone: 'ink',
            target: routeTargetForStatus('disabled', channelFilter),
          },
        ]
      : []

    return {
      descriptor,
      shortName,
      secondary: secondaryParts.join(' · '),
      links,
    }
  })
})

async function handleRetryAccountsSummary() {
  await statsApi.refreshAccountsSummary()
}

onActivated(() => {
  if (accountsSummaryState.value.error) {
    void handleRetryAccountsSummary()
  }
})
</script>

<style scoped>
.dashboard-summary-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 0.5rem 1rem;
  padding: 0.5rem 0.75rem;
  border: 1px solid hsl(var(--border));
  border-radius: var(--radius);
  background: hsl(var(--card));
  font-size: 0.75rem;
}

.dashboard-summary-bar__meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.35rem 0.85rem;
  min-width: 0;
}

.dashboard-summary-bar__time {
  font-family: var(--font-mono, monospace);
  font-weight: 600;
  color: hsl(var(--foreground));
  font-variant-numeric: tabular-nums;
}

.dashboard-summary-bar__time--error {
  color: hsl(var(--tone-error-strong, 0 72% 48%));
}

.dashboard-summary-bar__hint {
  color: hsl(var(--muted-foreground));
}

.dashboard-summary-bar__btn {
  display: inline-flex;
  align-items: center;
  gap: 0.35rem;
  padding: 0.25rem 0.6rem;
  border: 1px solid hsl(var(--border));
  border-radius: var(--radius);
  background: hsl(var(--background));
  color: hsl(var(--foreground));
  font-size: 0.72rem;
  font-weight: 600;
  cursor: pointer;
  transition: background-color 140ms ease, border-color 140ms ease;
}

.dashboard-summary-bar__btn:hover:not(:disabled) {
  background: hsl(var(--muted));
}

.dashboard-summary-bar__btn:disabled {
  opacity: 0.6;
  cursor: not-allowed;
}

.dashboard-summary-error {
  border: 2px solid hsl(var(--tone-error-strong, 0 72% 48%));
  border-radius: var(--radius);
  background: hsl(var(--tone-error-bg, 0 85% 96%));
  padding: 1rem 1.1rem;
}

.dashboard-summary-error__body {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.85rem;
}

.dashboard-summary-error__icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 2.25rem;
  height: 2.25rem;
  flex: 0 0 auto;
  border-radius: var(--radius);
  background: hsl(var(--card));
  color: hsl(var(--tone-error-strong, 0 72% 48%));
  border: 1px solid hsl(var(--tone-error-border, 0 65% 75%));
}

.dashboard-summary-error__title {
  margin: 0;
  font-size: 0.92rem;
  font-weight: 700;
  color: hsl(var(--tone-error-foreground, 0 72% 35%));
}

.dashboard-summary-error__desc {
  margin: 0.2rem 0 0;
  font-size: 0.78rem;
  color: hsl(var(--foreground));
}

.dashboard-summary-error__retry {
  padding: 0.4rem 0.85rem;
  border: 2px solid var(--bauhaus-ink, #2d2d2d);
  border-radius: var(--radius);
  background: hsl(var(--card));
  color: hsl(var(--foreground));
  font-size: 0.78rem;
  font-weight: 700;
  cursor: pointer;
  white-space: nowrap;
}

.dashboard-summary-error__retry:hover:not(:disabled) {
  background: hsl(var(--muted));
}

.dashboard-metric-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0.75rem;
}

@media (min-width: 768px) {
  .dashboard-metric-grid {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }
}

@media (min-width: 1280px) {
  .dashboard-metric-grid {
    grid-template-columns: repeat(6, minmax(0, 1fr));
  }
}

.dashboard-metric-card {
  position: relative;
  display: block;
  min-width: 0;
  min-height: 6.25rem;
  padding: 0.9rem 0.9rem 0.8rem;
  border: 2px solid var(--bauhaus-ink, #2d2d2d);
  border-radius: var(--radius);
  background: hsl(var(--card));
  box-shadow: var(--shadow-card, 3px 3px 0 0 var(--bauhaus-ink));
  overflow: hidden;
  text-decoration: none;
  color: inherit;
}

.dashboard-metric-card--link {
  cursor: pointer;
  transition: transform 140ms ease, box-shadow 140ms ease;
}

.dashboard-metric-card--link:hover,
.dashboard-metric-card--link:focus-visible {
  transform: translate(-1px, -1px);
  box-shadow: 4px 4px 0 0 var(--bauhaus-ink, #2d2d2d);
  outline: none;
}

html[data-theme='dark'] .dashboard-metric-card {
  border-color: hsl(var(--border));
  box-shadow: var(--shadow-card-soft, 0 4px 14px rgba(0, 0, 0, 0.45));
}

html[data-theme='dark'] .dashboard-metric-card--link:hover,
html[data-theme='dark'] .dashboard-metric-card--link:focus-visible {
  border-color: hsl(var(--foreground) / 0.55);
  box-shadow: 0 6px 18px rgba(0, 0, 0, 0.55);
}

.dashboard-metric-card::before {
  content: '';
  position: absolute;
  left: 0;
  right: 0;
  top: 0;
  height: 5px;
  background: var(--bauhaus-blue, #2d5da1);
}

.dashboard-metric-card--green::before {
  background: hsl(var(--tone-success-strong, 142 55% 38%));
}

.dashboard-metric-card--yellow::before {
  background: var(--bauhaus-yellow, #f5d76e);
}

.dashboard-metric-card--red::before {
  background: var(--bauhaus-red, #ff4d4d);
}

.dashboard-metric-card--ink::before {
  background: var(--bauhaus-ink, #2d2d2d);
}

.dashboard-metric-card__body {
  display: flex;
  min-width: 0;
  align-items: flex-start;
  justify-content: space-between;
  gap: 0.55rem;
}

.dashboard-metric-card__text {
  min-width: 0;
  flex: 1 1 auto;
}

.dashboard-metric-card__label {
  margin: 0;
  overflow: hidden;
  color: var(--bauhaus-grey, #9e9e9e);
  font-family: var(--font-display);
  font-size: 10px;
  font-weight: 600;
  letter-spacing: 0.1em;
  text-transform: uppercase;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.dashboard-metric-card__value {
  display: block;
  margin-top: 0.55rem;
  overflow: hidden;
  color: hsl(var(--foreground));
  font-family: var(--font-display);
  font-size: 1.65rem;
  font-weight: 700;
  letter-spacing: -0.04em;
  line-height: 1.05;
  font-variant-numeric: tabular-nums;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.dashboard-metric-card__meta {
  margin: 0.4rem 0 0;
  overflow: hidden;
  color: hsl(var(--muted-foreground));
  font-size: 0.68rem;
  line-height: 1.3;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.dashboard-metric-card__icon {
  display: inline-flex;
  width: 2.25rem;
  height: 2.25rem;
  flex: 0 0 auto;
  align-items: center;
  justify-content: center;
  border: 2px solid var(--bauhaus-ink, #2d2d2d);
  border-radius: var(--radius);
  box-shadow: 2px 2px 0 0 var(--bauhaus-ink, #2d2d2d);
  background: hsl(var(--tone-info-bg));
  color: var(--bauhaus-blue, #2d5da1);
}

html[data-theme='dark'] .dashboard-metric-card__icon {
  border-color: var(--bauhaus-ink, #f2f2f2);
  box-shadow: 0 2px 6px rgba(0, 0, 0, 0.45);
}

.dashboard-metric-card--green .dashboard-metric-card__icon {
  background: hsl(var(--tone-success-bg));
  color: hsl(var(--tone-success-strong));
}

.dashboard-metric-card--yellow .dashboard-metric-card__icon {
  background: var(--bauhaus-postit, #fff9c4);
  color: var(--bauhaus-ink, #2d2d2d);
}

.dashboard-metric-card--red .dashboard-metric-card__icon {
  background: hsl(var(--tone-error-bg));
  color: hsl(var(--tone-error-strong));
}

.dashboard-metric-card--ink .dashboard-metric-card__icon {
  background: var(--bauhaus-paper-2, #f5f0e6);
  color: var(--bauhaus-grey, #6b6b6b);
}

.dashboard-metric-card__glyph {
  width: 1rem;
  height: 1rem;
}

/* 额度卡：数值区换成双行对照，不占大号单数字 */
.dashboard-metric-card--quota {
  min-height: 6.25rem;
}

.dashboard-quota-rows {
  display: grid;
  gap: 0.32rem;
  margin: 0.55rem 0 0;
}

.dashboard-quota-row {
  display: flex;
  min-width: 0;
  align-items: baseline;
  justify-content: space-between;
  gap: 0.4rem;
}

.dashboard-quota-row dt {
  margin: 0;
  color: hsl(var(--muted-foreground));
  font-size: 0.72rem;
  font-weight: 600;
  white-space: nowrap;
}

.dashboard-quota-row dd {
  display: inline-flex;
  min-width: 0;
  align-items: baseline;
  justify-content: flex-end;
  gap: 0.22rem;
  margin: 0;
  color: hsl(var(--foreground));
  font-variant-numeric: tabular-nums;
}

.dashboard-quota-row strong {
  font-family: var(--font-display);
  font-size: 1rem;
  font-weight: 700;
  letter-spacing: -0.03em;
  line-height: 1.1;
}

.dashboard-quota-row span {
  color: hsl(var(--muted-foreground));
  font-size: 0.66rem;
  font-weight: 500;
  white-space: nowrap;
}

.dashboard-channel-item {
  display: flex;
  flex-direction: column;
  gap: 0.4rem;
  min-width: 0;
}

.dashboard-channel-drilldown {
  display: flex;
  flex-wrap: wrap;
  gap: 0.35rem;
}

.dashboard-channel-pill {
  display: inline-flex;
  align-items: center;
  gap: 0.25rem;
  padding: 0.18rem 0.5rem;
  border: 1px solid hsl(var(--border));
  border-radius: var(--radius);
  background: hsl(var(--card));
  color: hsl(var(--foreground));
  font-size: 0.7rem;
  line-height: 1.25;
  text-decoration: none;
  font-variant-numeric: tabular-nums;
  transition: background-color 120ms ease, border-color 120ms ease;
}

.dashboard-channel-pill:hover,
.dashboard-channel-pill:focus-visible {
  background: hsl(var(--muted));
  border-color: hsl(var(--foreground) / 0.45);
  outline: none;
}

.dashboard-channel-pill strong {
  font-family: var(--font-display);
  font-weight: 700;
}

.dashboard-channel-pill--green strong {
  color: hsl(var(--tone-success-strong, 142 55% 38%));
}

.dashboard-channel-pill--yellow strong {
  color: hsl(var(--tone-warning-foreground, 38 80% 35%));
}

.dashboard-channel-pill--red strong {
  color: hsl(var(--tone-error-strong, 0 72% 48%));
}

.dashboard-channel-pill--ink strong {
  color: hsl(var(--muted-foreground));
}

@media (max-width: 640px) {
  .dashboard-metric-card__value {
    font-size: 1.4rem;
  }
}
</style>

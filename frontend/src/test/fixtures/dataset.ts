import type {
  AccountDetailRecord,
  AccountPoolSummary,
  AccountQuota,
  AccountRecord,
  CallTrendPoint,
  ChannelBalanceRollup,
  ChannelOverviewItem,
  ChartRange,
  ModelShareItem,
  OverviewSnapshot,
} from '@/contracts/console'
import type { AccountChannel } from '@/lib/routes'

export const DEMO_SNAPSHOT_AT = '2026-12-29 13:20:00'

export const LONG_CHINESE_GROUP =
  '高并发灰度保障组（长中文分组名截断与抽屉完整展示验证）'

function imgQuota(remaining: number, limit = 20): AccountQuota {
  return {
    kind: 'numeric',
    unit: 'images_per_day',
    remaining,
    limit,
    label: `${remaining} / ${limit} 张`,
  }
}

function imgUnlimited(): AccountQuota {
  return {
    kind: 'unlimited',
    unit: 'images_per_day',
    label: '无限（无日上限）',
  }
}

function imgUnknown(): AccountQuota {
  return {
    kind: 'unknown',
    unit: 'images_per_day',
    label: '未知（待探测）',
  }
}

function creditsQuota(remaining: number): AccountQuota {
  return {
    kind: 'numeric',
    unit: 'credits',
    remaining,
    label: `${remaining} 积分`,
  }
}

function creditsUnlimited(): AccountQuota {
  return {
    kind: 'unlimited',
    unit: 'credits',
    label: '无限积分池',
  }
}

function creditsUnknown(): AccountQuota {
  return {
    kind: 'unknown',
    unit: 'credits',
    label: '未知（未同步）',
  }
}

/**
 * F0 唯一确定性 24 条合成样本（零真实凭据、非生产指标）：
 * - ChatGPT：16（正常 13、限流 1、异常 1、禁用 1，含 web 与 codex 双线路）
 * - Vivify ：2 （正常 1、限流 1）
 * - igly   ：6 （正常 5、禁用 1）
 * 汇总：总数 24 = 正常 19 + 限流 2 + 异常 1 + 禁用 2
 */
export const DEMO_ACCOUNT_DETAILS: readonly AccountDetailRecord[] = [
  // --- Vivify（2 条：正常 1，限流 1）---
  {
    id: 'acc-vvfy-01',
    identifier: 'vivify-studio-01@demo.local',
    channel: 'vivify',
    routeLine: 'vivify',
    status: 'normal',
    statusSummary: '状态健康，会话有效',
    statusReason: '最近一次积分探测正常返回，会话令牌在有效期内。',
    cooldownUntil: null,
    group: '主力生产组',
    quota: creditsQuota(420),
    lastCheckedAt: '2026-12-29 13:18',
    recentCalls24h: 96,
    lastUsedAt: '2026-12-29 13:16',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据操作与真实探活将在 F2 接入。',
  },
  {
    id: 'acc-vvfy-02',
    identifier: 'vivify-burst-02-长中文备注测试账号@demo.local',
    channel: 'vivify',
    routeLine: 'vivify',
    status: 'limited',
    statusSummary: '触发上游限流冷却',
    statusReason:
      '最近连续高并发出图触发 Vivify 窗口限流（含待验证队列保护），当前处于临时冷却状态，预计 12 分钟后自动恢复调度。',
    cooldownUntil: '2026-12-29 13:32',
    group: '主力生产组',
    quota: creditsQuota(0),
    lastCheckedAt: '2026-12-29 13:19',
    recentCalls24h: 120,
    lastUsedAt: '2026-12-29 13:17',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，解除冷却与真实探活将在 F2 接入。',
  },

  // --- ChatGPT（16 条：正常 13，限流 1，异常 1，禁用 1；覆盖 web 与 codex）---
  {
    id: 'acc-cgpt-01',
    identifier: 'cgpt-web-01@demo.local',
    channel: 'chatgpt',
    routeLine: 'web',
    status: 'normal',
    statusSummary: 'Web 线路可调度',
    statusReason: 'OAuth 访问令牌有效，当日软上限充足。',
    cooldownUntil: null,
    group: '主力生产组',
    quota: imgQuota(18, 20),
    lastCheckedAt: '2026-12-29 13:15',
    recentCalls24h: 42,
    lastUsedAt: '2026-12-29 13:14',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与续期将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-02',
    identifier: 'cgpt-codex-02@demo.local',
    channel: 'chatgpt',
    routeLine: 'codex',
    status: 'normal',
    statusSummary: 'Codex 线路可调度',
    statusReason: 'Codex JWT 线路探测正常，参考图内嵌编辑可用。',
    cooldownUntil: null,
    group: '主力生产组',
    quota: imgUnlimited(),
    lastCheckedAt: '2026-12-29 13:15',
    recentCalls24h: 46,
    lastUsedAt: '2026-12-29 13:19',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与续期将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-03',
    identifier: 'cgpt-web-03@demo.local',
    channel: 'chatgpt',
    routeLine: 'web',
    status: 'normal',
    statusSummary: 'Web 线路可调度',
    statusReason: '运行正常，最近无 429 或上游校验异常。',
    cooldownUntil: null,
    group: LONG_CHINESE_GROUP,
    quota: imgQuota(14, 20),
    lastCheckedAt: '2026-12-29 13:12',
    recentCalls24h: 31,
    lastUsedAt: '2026-12-29 13:09',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与续期将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-04',
    identifier: 'cgpt-codex-04@demo.local',
    channel: 'chatgpt',
    routeLine: 'codex',
    status: 'normal',
    statusSummary: 'Codex 线路可调度',
    statusReason: '运行正常，单飞续期窗口健康。',
    cooldownUntil: null,
    group: '主力生产组',
    quota: imgQuota(16, 20),
    lastCheckedAt: '2026-12-29 13:11',
    recentCalls24h: 31,
    lastUsedAt: '2026-12-29 13:10',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与续期将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-05',
    identifier: 'cgpt-web-05@demo.local',
    channel: 'chatgpt',
    routeLine: 'web',
    status: 'normal',
    statusSummary: 'Web 线路可调度',
    statusReason: '首次导入后尚未执行额度探测，可正常接收调度。',
    cooldownUntil: null,
    group: '默认分组',
    quota: imgUnknown(),
    lastCheckedAt: '2026-12-29 12:50',
    recentCalls24h: 12,
    lastUsedAt: '2026-12-29 12:41',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与续期将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-06',
    identifier: 'cgpt-codex-06@demo.local',
    channel: 'chatgpt',
    routeLine: 'codex',
    status: 'normal',
    statusSummary: 'Codex 线路可调度',
    statusReason: 'Codex 线路运行平稳，延迟处于均值区间。',
    cooldownUntil: null,
    group: LONG_CHINESE_GROUP,
    quota: imgQuota(11, 20),
    lastCheckedAt: '2026-12-29 13:08',
    recentCalls24h: 47,
    lastUsedAt: '2026-12-29 13:02',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与续期将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-07',
    identifier: 'cgpt-web-07@demo.local',
    channel: 'chatgpt',
    routeLine: 'web',
    status: 'normal',
    statusSummary: 'Web 线路可调度',
    statusReason: '账号处于健康池中，当日剩余张数正常。',
    cooldownUntil: null,
    group: '默认分组',
    quota: imgQuota(19, 20),
    lastCheckedAt: '2026-12-29 13:06',
    recentCalls24h: 18,
    lastUsedAt: '2026-12-29 12:55',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与续期将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-08',
    identifier: 'cgpt-web-08@demo.local',
    channel: 'chatgpt',
    routeLine: 'web',
    status: 'normal',
    statusSummary: 'Web 线路可调度',
    statusReason: '账号运行正常，代理出口健康。',
    cooldownUntil: null,
    group: '默认分组',
    quota: imgQuota(12, 20),
    lastCheckedAt: '2026-12-29 13:04',
    recentCalls24h: 26,
    lastUsedAt: '2026-12-29 12:59',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与续期将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-09',
    identifier: 'cgpt-codex-09@demo.local',
    channel: 'chatgpt',
    routeLine: 'codex',
    status: 'normal',
    statusSummary: 'Codex 线路可调度',
    statusReason: '账号运行正常，近 24 小时成功率 100%。',
    cooldownUntil: null,
    group: '主力生产组',
    quota: imgQuota(9, 20),
    lastCheckedAt: '2026-12-29 13:01',
    recentCalls24h: 39,
    lastUsedAt: '2026-12-29 12:58',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与续期将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-10',
    identifier: 'cgpt-web-10@demo.local',
    channel: 'chatgpt',
    routeLine: 'web',
    status: 'normal',
    statusSummary: 'Web 线路可调度',
    statusReason: '账号健康，备用轮转池成员。',
    cooldownUntil: null,
    group: '备用弹性组',
    quota: imgQuota(20, 20),
    lastCheckedAt: '2026-12-29 12:58',
    recentCalls24h: 7,
    lastUsedAt: '2026-12-29 11:40',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与续期将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-11',
    identifier: 'cgpt-codex-11@demo.local',
    channel: 'chatgpt',
    routeLine: 'codex',
    status: 'normal',
    statusSummary: 'Codex 线路可调度',
    statusReason: '运行正常，已开启软上限护栏。',
    cooldownUntil: null,
    group: '备用弹性组',
    quota: imgQuota(15, 20),
    lastCheckedAt: '2026-12-29 12:55',
    recentCalls24h: 22,
    lastUsedAt: '2026-12-29 12:34',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与续期将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-12',
    identifier: 'cgpt-web-12@demo.local',
    channel: 'chatgpt',
    routeLine: 'web',
    status: 'normal',
    statusSummary: 'Web 线路可调度',
    statusReason: '运行正常，最近一次探活通过。',
    cooldownUntil: null,
    group: '默认分组',
    quota: imgQuota(17, 20),
    lastCheckedAt: '2026-12-29 12:52',
    recentCalls24h: 19,
    lastUsedAt: '2026-12-29 12:48',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与续期将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-13',
    identifier: 'cgpt-web-13@demo.local',
    channel: 'chatgpt',
    routeLine: 'web',
    status: 'normal',
    statusSummary: 'Web 线路可调度',
    statusReason: '运行正常，当日剩余额度较低但尚未触顶。',
    cooldownUntil: null,
    group: '主力生产组',
    quota: imgQuota(3, 20),
    lastCheckedAt: '2026-12-29 13:14',
    recentCalls24h: 27,
    lastUsedAt: '2026-12-29 13:12',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与续期将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-14',
    identifier: 'cgpt-web-14@demo.local',
    channel: 'chatgpt',
    routeLine: 'web',
    status: 'limited',
    statusSummary: '账号待验证（归入限流）',
    statusReason:
      '生图接口触发临时冷却与账号待验证标记（按有效状态口径归入限流，与图片任务待核验无关），预计 18 分钟后复检。',
    cooldownUntil: '2026-12-29 13:38',
    group: LONG_CHINESE_GROUP,
    quota: imgQuota(0, 20),
    lastCheckedAt: '2026-12-29 13:17',
    recentCalls24h: 36,
    lastUsedAt: '2026-12-29 13:15',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，解除冷却将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-15',
    identifier: 'cgpt-codex-15@demo.local',
    channel: 'chatgpt',
    routeLine: 'codex',
    status: 'abnormal',
    statusSummary: '上游鉴权失效（401）',
    statusReason:
      '最近一次单飞 OAuth 续期返回凭据失效，需管理员在 F2 正式版中核对并更新刷新令牌。',
    cooldownUntil: null,
    group: '主力生产组',
    quota: imgUnknown(),
    lastCheckedAt: '2026-12-29 13:05',
    recentCalls24h: 9,
    lastUsedAt: '2026-12-29 10:12',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，令牌更新将在 F2 接入。',
  },
  {
    id: 'acc-cgpt-16',
    identifier: 'cgpt-web-16@demo.local',
    channel: 'chatgpt',
    routeLine: 'web',
    status: 'disabled',
    statusSummary: '管理员手动停用',
    statusReason: '已由管理员暂停参与路由调度，保留历史配置以备后续恢复。',
    cooldownUntil: null,
    group: '备用弹性组',
    quota: imgQuota(20, 20),
    lastCheckedAt: '2026-12-28 21:30',
    recentCalls24h: 0,
    lastUsedAt: '2026-12-27 19:22',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，启停切换将在 F2 接入。',
  },

  // --- igly（6 条：正常 5，禁用 1）---
  {
    id: 'acc-igly-01',
    identifier: 'igly-render-01@demo.local',
    channel: 'igly',
    routeLine: 'igly',
    status: 'normal',
    statusSummary: '状态健康，积分充足',
    statusReason: 'tRPC 积分探测正常，同步与排队出图均可用。',
    cooldownUntil: null,
    group: '主力生产组',
    quota: creditsQuota(1280),
    lastCheckedAt: '2026-12-29 13:16',
    recentCalls24h: 44,
    lastUsedAt: '2026-12-29 13:13',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与探活将在 F2 接入。',
  },
  {
    id: 'acc-igly-02',
    identifier: 'igly-render-02@demo.local',
    channel: 'igly',
    routeLine: 'igly',
    status: 'normal',
    statusSummary: '状态健康，企业积分池',
    statusReason: '绑定企业不限量套餐，近 24 小时无排队超时。',
    cooldownUntil: null,
    group: '主力生产组',
    quota: creditsUnlimited(),
    lastCheckedAt: '2026-12-29 13:14',
    recentCalls24h: 56,
    lastUsedAt: '2026-12-29 13:11',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与探活将在 F2 接入。',
  },
  {
    id: 'acc-igly-03',
    identifier: 'igly-render-03@demo.local',
    channel: 'igly',
    routeLine: 'igly',
    status: 'normal',
    statusSummary: '状态健康，待同步积分',
    statusReason: '生图路由正常，但最近一次余额字段未返回，显示为未知。',
    cooldownUntil: null,
    group: '默认分组',
    quota: creditsUnknown(),
    lastCheckedAt: '2026-12-29 13:02',
    recentCalls24h: 21,
    lastUsedAt: '2026-12-29 12:47',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与探活将在 F2 接入。',
  },
  {
    id: 'acc-igly-04',
    identifier: 'igly-render-04@demo.local',
    channel: 'igly',
    routeLine: 'igly',
    status: 'normal',
    statusSummary: '状态健康，积分充足',
    statusReason: '同步出图延迟稳定在 3.2s 左右。',
    cooldownUntil: null,
    group: '默认分组',
    quota: creditsQuota(640),
    lastCheckedAt: '2026-12-29 13:00',
    recentCalls24h: 34,
    lastUsedAt: '2026-12-29 12:51',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与探活将在 F2 接入。',
  },
  {
    id: 'acc-igly-05',
    identifier: 'igly-render-05@demo.local',
    channel: 'igly',
    routeLine: 'igly',
    status: 'normal',
    statusSummary: '状态健康，积分充足',
    statusReason: '备用弹性池正常在线，随时承接溢流流量。',
    cooldownUntil: null,
    group: '备用弹性组',
    quota: creditsQuota(910),
    lastCheckedAt: '2026-12-29 12:56',
    recentCalls24h: 15,
    lastUsedAt: '2026-12-29 12:20',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，凭据管理与探活将在 F2 接入。',
  },
  {
    id: 'acc-igly-06',
    identifier: 'igly-render-06@demo.local',
    channel: 'igly',
    routeLine: 'igly',
    status: 'disabled',
    statusSummary: '管理员手动停用',
    statusReason: '积分已清零，管理员手动停用等待充值后重新启用。',
    cooldownUntil: null,
    group: '备用弹性组',
    quota: creditsQuota(0),
    lastCheckedAt: '2026-12-28 18:10',
    recentCalls24h: 0,
    lastUsedAt: '2026-12-28 16:05',
    readOnlyNotice: 'F0 样板仅展示脱敏只读信息，启停切换将在 F2 接入。',
  },
] as const

export function toAccountSummaryRecord(
  detail: AccountDetailRecord,
): AccountRecord {
  return {
    id: detail.id,
    identifier: detail.identifier,
    channel: detail.channel,
    routeLine: detail.routeLine,
    status: detail.status,
    statusSummary: detail.statusSummary,
    statusReason: detail.statusReason,
    group: detail.group,
    quota: detail.quota,
    lastCheckedAt: detail.lastCheckedAt,
    lastUsedAt: detail.lastUsedAt,
  }
}

export function summarizePool(
  accounts: readonly AccountRecord[],
): AccountPoolSummary {
  const counts: AccountPoolSummary = {
    total: accounts.length,
    normal: 0,
    limited: 0,
    abnormal: 0,
    disabled: 0,
  }
  for (const acc of accounts) {
    counts[acc.status] += 1
  }
  return counts
}

function rollupChannelBalance(
  accounts: readonly AccountRecord[],
  unit: 'images_per_day' | 'credits',
): ChannelBalanceRollup {
  let numericTotal = 0
  let unlimitedCount = 0
  let unknownCount = 0
  let zeroCount = 0

  for (const acc of accounts) {
    if (acc.quota.kind === 'unlimited') {
      unlimitedCount += 1
    } else if (acc.quota.kind === 'unknown') {
      unknownCount += 1
    } else {
      const val = acc.quota.remaining ?? 0
      numericTotal += val
      if (val === 0) zeroCount += 1
    }
  }

  const unitLabel = unit === 'images_per_day' ? '张/日' : '积分'
  const notes: string[] = []
  if (unlimitedCount > 0) notes.push(`无限 ${unlimitedCount}`)
  if (unknownCount > 0) notes.push(`未知 ${unknownCount}`)
  if (zeroCount > 0) notes.push(`零额 ${zeroCount}`)

  const suffix = notes.length > 0 ? `（另含 ${notes.join(' · ')}）` : ''
  return {
    unit,
    numericTotal,
    unlimitedCount,
    unknownCount,
    zeroCount,
    formattedSummary: `${numericTotal.toLocaleString('zh-CN')} ${unitLabel}${suffix}`,
  }
}

const CHANNEL_META: Record<
  AccountChannel,
  { label: string; routesLabel: string; unit: 'images_per_day' | 'credits' }
> = {
  chatgpt: {
    label: 'ChatGPT',
    routesLabel: 'Web / Codex 双线路',
    unit: 'images_per_day',
  },
  vivify: {
    label: 'Vivify',
    routesLabel: '8 款 vivify-* 模型',
    unit: 'credits',
  },
  igly: {
    label: 'igly',
    routesLabel: '8 款 igly-* 模型',
    unit: 'credits',
  },
}

const HOURLY_TREND: readonly CallTrendPoint[] = [
  { bucket: '14:00', success: 42, failedOrLimited: 2, total: 44, channels: { chatgpt: 23, vivify: 11, igly: 10 } },
  { bucket: '16:00', success: 56, failedOrLimited: 3, total: 59, channels: { chatgpt: 31, vivify: 15, igly: 13 } },
  { bucket: '18:00', success: 68, failedOrLimited: 4, total: 72, channels: { chatgpt: 38, vivify: 19, igly: 15 } },
  { bucket: '20:00', success: 94, failedOrLimited: 7, total: 101, channels: { chatgpt: 53, vivify: 26, igly: 22 } },
  { bucket: '22:00', success: 86, failedOrLimited: 5, total: 91, channels: { chatgpt: 47, vivify: 24, igly: 20 } },
  { bucket: '00:00', success: 49, failedOrLimited: 1, total: 50, channels: { chatgpt: 26, vivify: 14, igly: 10 } },
  { bucket: '02:00', success: 31, failedOrLimited: 1, total: 32, channels: { chatgpt: 16, vivify: 9, igly: 7 } },
  { bucket: '04:00', success: 28, failedOrLimited: 0, total: 28, channels: { chatgpt: 14, vivify: 8, igly: 6 } },
  { bucket: '06:00', success: 39, failedOrLimited: 2, total: 41, channels: { chatgpt: 21, vivify: 11, igly: 9 } },
  { bucket: '08:00', success: 64, failedOrLimited: 4, total: 68, channels: { chatgpt: 35, vivify: 19, igly: 14 } },
  { bucket: '10:00', success: 92, failedOrLimited: 6, total: 98, channels: { chatgpt: 50, vivify: 28, igly: 20 } },
  { bucket: '12:00', success: 103, failedOrLimited: 11, total: 114, channels: { chatgpt: 58, vivify: 32, igly: 24 } },
]

const MODELS = [
  { model: 'gpt-image-2.6', channel: 'chatgpt' },
  { model: 'vivify-flux-pro', channel: 'vivify' },
  { model: 'igly-imagen-3', channel: 'igly' },
  { model: 'vivify-studio-xl', channel: 'vivify' },
  { model: 'igly-canvas-v2', channel: 'igly' },
] as const

const DAY_MS = 86_400_000
const snapshotDay = DEMO_SNAPSHOT_AT.slice(0, 10)
const snapshotTime = Date.parse(snapshotDay)

// 从快照日倒序拆开原七日样本，保留各日趋势和七日模型合计。
const lastWeek = [
  // 快照当日只计入午夜后的 431 次；前一日包含近 24 小时窗口的其余 367 次。
  { failed: 25, calls: [220, 85, 62, 36, 28] },
  { failed: 57, calls: [644, 247, 168, 92, 46] },
  { failed: 41, calls: [440, 168, 135, 62, 52] },
  { failed: 39, calls: [419, 146, 115, 49, 52] },
  { failed: 22, calls: [318, 127, 80, 54, 33] },
  { failed: 31, calls: [380, 147, 104, 48, 36] },
  { failed: 28, calls: [325, 124, 98, 55, 38] },
]

function daysAgo(date: string) {
  const time = Date.parse(date)
  const offset = (snapshotTime - time) / DAY_MS
  if (
    !Number.isInteger(offset) ||
    offset < 0 ||
    offset >= 365 ||
    new Date(time).toISOString().slice(0, 10) !== date
  ) {
    throw new RangeError('日期须为快照日及之前 365 天内的有效 ISO 日期')
  }
  return offset
}

function chartData(range: ChartRange) {
  if (range === '24h') {
    return {
      trend: HOURLY_TREND.map((p) => ({ ...p, channels: { ...p.channels } })),
      calls: [412, 152, 118, 64, 52],
      label: '近 24 小时',
      description: '2026-12-28 14:00 – 2026-12-29 13:20（每 2 小时聚合）',
    }
  }

  const start = range === '7d' ? 6 : daysAgo(range.start)
  const end = range === '7d' ? 0 : daysAgo(range.end)
  if (start < end) throw new RangeError('开始日期不能晚于结束日期')

  const calls = MODELS.map(() => 0)
  const trend: CallTrendPoint[] = []
  const iso = (offset: number) =>
    new Date(snapshotTime - offset * DAY_MS).toISOString().slice(0, 10)
  const span = `${iso(start)} – ${iso(end)}`
  const spansYears = iso(start).slice(0, 4) !== iso(end).slice(0, 4)
  for (let day = start; day >= end; day--) {
    // 用距快照日的偏移合成更早记录，不用查询中的相对位置，保证相交区间可加。
    const sample = lastWeek[day] ?? {
      failed: 12 + (day * 17) % 35,
      calls: [280, 112, 82, 43, 27].map(
        (base, i) => base + (day * (43 + i * 6)) % Math.ceil(base * 0.6),
      ),
    }
    const total = sample.calls.reduce((sum, n, i) => {
      calls[i] = (calls[i] ?? 0) + n
      return sum + n
    }, 0)
    trend.push({
      bucket: spansYears ? iso(day) : iso(day).slice(5),
      success: total - sample.failed,
      failedOrLimited: sample.failed,
      total,
      channels: {
        chatgpt: sample.calls[0] ?? 0,
        vivify: (sample.calls[1] ?? 0) + (sample.calls[3] ?? 0),
        igly: (sample.calls[2] ?? 0) + (sample.calls[4] ?? 0),
      },
    })
  }
  return {
    trend,
    calls,
    label: range === '7d' ? '近 7 天' : span,
    description: `${span}（按自然日聚合）`,
  }
}

export function computeOverviewSnapshot(
  accounts: readonly AccountRecord[],
  chartRange: ChartRange,
): OverviewSnapshot {
  const pool = summarizePool(accounts)

  const channels: ChannelOverviewItem[] = (
    ['chatgpt', 'vivify', 'igly'] as const
  ).map((channel) => {
    const channelAccounts = accounts.filter((a) => a.channel === channel)
    const counts = summarizePool(channelAccounts)
    const meta = CHANNEL_META[channel]
    const healthStatus =
      counts.abnormal > 0
        ? 'attention'
        : counts.limited > 0
          ? 'degraded'
          : 'healthy'
    return {
      channel,
      label: meta.label,
      routesLabel: meta.routesLabel,
      counts,
      balance: rollupChannelBalance(channelAccounts, meta.unit),
      healthStatus,
    }
  })

  const { trend, calls, label, description } = chartData(chartRange)
  const totalCallsInRange = trend.reduce((sum, p) => sum + p.total, 0)
  const modelShares: ModelShareItem[] = MODELS.map((item, i) => {
    const count = calls[i] ?? 0
    return {
      ...item,
      calls: count,
      sharePercent: Math.round((count / totalCallsInRange) * 1000) / 10,
    }
  })

  return {
    snapshotAt: DEMO_SNAPSHOT_AT,
    pool,
    channels,
    chartRange,
    chartRangeLabel: label,
    chartWindowDescription: description,
    totalCallsInRange,
    callTrend: trend,
    modelShares,
  }
}

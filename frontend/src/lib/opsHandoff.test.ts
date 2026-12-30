import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  DEFAULT_OPS_HANDOFF_TTL_MS,
  MAX_OPS_HANDOFF_TTL_MS,
  OPS_HANDOFF_TARGET_PATHS,
  SAFE_OPS_TASK_ID_RE,
  clearOpsHandoff,
  clearOpsHandoffIfNotTargeting,
  consumeOpsHandoff,
  isValidOpsTaskId,
  normalizeOpsTaskId,
  peekOpsHandoffTargetPath,
  setOpsHandoff,
  setOpsHandoffSessionEpochReader,
  targetPathForHandoffKind,
  type OpsHandoffPayload,
} from './opsHandoff'

const __dirname = path.dirname(fileURLToPath(import.meta.url))

describe('opsHandoff 同标签页单槽内存一次性交接', () => {
  beforeEach(() => {
    clearOpsHandoff()
    setOpsHandoffSessionEpochReader(null)
  })

  afterEach(() => {
    clearOpsHandoff()
    setOpsHandoffSessionEpochReader(null)
  })

  it('校验并规范化 taskId，严格排除 .、..、内含 ..、空白、分隔符与超长值', () => {
    expect(SAFE_OPS_TASK_ID_RE.test('ImgTask_v1.2:ok-01')).toBe(true)
    expect(isValidOpsTaskId('ImgTask_v1.2:ok-01')).toBe(true)
    expect(isValidOpsTaskId('a'.repeat(128))).toBe(true)
    // isValidOpsTaskId 不允许首尾空白，normalizeOpsTaskId 去空白后保留大小写精确
    expect(isValidOpsTaskId('  ImgTask_v1.2:ok-01  ')).toBe(false)
    expect(normalizeOpsTaskId('  ImgTask_v1.2:ok-01  ')).toBe(
      'ImgTask_v1.2:ok-01',
    )

    const invalidIds = [
      '',
      '   ',
      '.',
      '..',
      'a..b',
      '..imgtask',
      'imgtask..',
      '../secret',
      'img/1',
      'img\\1',
      'img%2f1',
      'img 1',
      'a'.repeat(129),
    ]
    for (const badId of invalidIds) {
      expect(isValidOpsTaskId(badId), `应拒绝非法 ID: ${badId}`).toBe(false)
      expect(normalizeOpsTaskId(badId), `应规范化为空: ${badId}`).toBe('')
      expect(
        setOpsHandoff({ kind: 'gallery_task', taskId: badId }),
        `setOpsHandoff 应拒绝: ${badId}`,
      ).toBe(false)
      expect(peekOpsHandoffTargetPath()).toBeNull()
    }

    expect(isValidOpsTaskId(123)).toBe(false)
    expect(isValidOpsTaskId(null)).toBe(false)
    expect(normalizeOpsTaskId(undefined)).toBe('')
  })

  it('正确映射目标路由路径并支持 imageIndex: 0 精确保留、一次消费即焚与类型隔离', () => {
    expect(OPS_HANDOFF_TARGET_PATHS).toEqual({
      gallery_task: '/gallery',
      pending_task: '/debug',
    })
    expect(targetPathForHandoffKind('gallery_task')).toBe('/gallery')
    expect(targetPathForHandoffKind('pending_task')).toBe('/debug')

    const baseNow = 1_700_000_000_000
    expect(
      setOpsHandoff(
        { kind: 'gallery_task', taskId: 'imgtask_Zero-0', imageIndex: 0 },
        { sessionEpoch: 3, nowMs: baseNow },
      ),
    ).toBe(true)
    expect(peekOpsHandoffTargetPath()).toBe('/gallery')

    // 类型不匹配返回 null 且不提前销毁
    expect(
      consumeOpsHandoff('pending_task', 3, { nowMs: baseNow + 100 }),
    ).toBeNull()
    expect(peekOpsHandoffTargetPath()).toBe('/gallery')

    // 匹配消费一次即焚，imageIndex: 0 精确保留
    expect(
      consumeOpsHandoff('gallery_task', 3, { nowMs: baseNow + 200 }),
    ).toEqual({
      kind: 'gallery_task',
      taskId: 'imgtask_Zero-0',
      imageIndex: 0,
    })
    expect(peekOpsHandoffTargetPath()).toBeNull()

    // 二次消费为空
    expect(
      consumeOpsHandoff('gallery_task', 3, { nowMs: baseNow + 250 }),
    ).toBeNull()

    // 非法 imageIndex（负数/小数/NaN）不保留
    setOpsHandoff(
      { kind: 'gallery_task', taskId: 'imgtask_neg', imageIndex: -1 },
      { sessionEpoch: 1, nowMs: baseNow },
    )
    expect(
      consumeOpsHandoff('gallery_task', 1, { nowMs: baseNow + 10 }),
    ).toEqual({
      kind: 'gallery_task',
      taskId: 'imgtask_neg',
    })

    // 绝不接受并剥离任何私夹字段（resolution_token / rel / snapshot）
    const tainted = {
      kind: 'pending_task',
      taskId: 'imgtask_clean',
      resolution_token: 'SECRET_TOKEN',
      rel: '2026/a.png',
      snapshot: { secret: true },
    } as unknown as OpsHandoffPayload
    expect(setOpsHandoff(tainted, { sessionEpoch: 1, nowMs: baseNow })).toBe(
      true,
    )
    const consumed = consumeOpsHandoff('pending_task', 1, {
      nowMs: baseNow + 10,
    })
    expect(consumed).toEqual({
      kind: 'pending_task',
      taskId: 'imgtask_clean',
    })
    expect('resolution_token' in (consumed as Record<string, unknown>)).toBe(
      false,
    )
    expect('rel' in (consumed as Record<string, unknown>)).toBe(false)
    expect('snapshot' in (consumed as Record<string, unknown>)).toBe(false)
  })

  it('严格执行 15s 默认 TTL 过期与 60s 上限钳位', () => {
    expect(DEFAULT_OPS_HANDOFF_TTL_MS).toBe(15_000)
    expect(MAX_OPS_HANDOFF_TTL_MS).toBe(60_000)

    const baseNow = 1_700_000_000_000

    // 默认 15s：边界内有效，超出 1ms 即过期并清空
    setOpsHandoff(
      { kind: 'pending_task', taskId: 'imgtask_ttl_15s' },
      { nowMs: baseNow },
    )
    expect(
      consumeOpsHandoff('pending_task', {
        nowMs: baseNow + DEFAULT_OPS_HANDOFF_TTL_MS + 1,
      }),
    ).toBeNull()
    expect(peekOpsHandoffTargetPath()).toBeNull()

    setOpsHandoff(
      { kind: 'pending_task', taskId: 'imgtask_ttl_exact' },
      { nowMs: baseNow },
    )
    expect(
      consumeOpsHandoff('pending_task', {
        nowMs: baseNow + DEFAULT_OPS_HANDOFF_TTL_MS,
      }),
    ).toEqual({ kind: 'pending_task', taskId: 'imgtask_ttl_exact' })

    // 超过 60s 的 ttlMs 被钳位至 60s
    setOpsHandoff(
      { kind: 'gallery_task', taskId: 'imgtask_ttl_clamped' },
      { ttlMs: 300_000, nowMs: baseNow },
    )
    expect(
      consumeOpsHandoff('gallery_task', {
        nowMs: baseNow + MAX_OPS_HANDOFF_TTL_MS + 1,
      }),
    ).toBeNull()
    expect(peekOpsHandoffTargetPath()).toBeNull()

    setOpsHandoff(
      { kind: 'gallery_task', taskId: 'imgtask_ttl_60s_ok' },
      { ttlMs: 300_000, nowMs: baseNow },
    )
    expect(
      consumeOpsHandoff('gallery_task', {
        nowMs: baseNow + MAX_OPS_HANDOFF_TTL_MS,
      }),
    ).toEqual({ kind: 'gallery_task', taskId: 'imgtask_ttl_60s_ok' })
  })

  it('会话代次变更、非目标路径导航与强制导航旁路均立即清空挂起交接', async () => {
    const baseNow = 1_700_000_000_000
    let currentEpoch = 10
    setOpsHandoffSessionEpochReader(() => currentEpoch)

    // 会话换代立即清空
    setOpsHandoff(
      { kind: 'pending_task', taskId: 'imgtask_epoch' },
      { nowMs: baseNow },
    )
    currentEpoch = 11
    expect(
      consumeOpsHandoff('pending_task', { nowMs: baseNow + 10 }),
    ).toBeNull()
    expect(peekOpsHandoffTargetPath()).toBeNull()

    // 目标路径保留，非目标路径立即清理
    setOpsHandoff(
      { kind: 'gallery_task', taskId: 'imgtask_nav_ok', imageIndex: 2 },
      { nowMs: baseNow },
    )
    clearOpsHandoffIfNotTargeting('/gallery')
    expect(peekOpsHandoffTargetPath()).toBe('/gallery')
    clearOpsHandoffIfNotTargeting('/gallery/')
    expect(peekOpsHandoffTargetPath()).toBe('/gallery')

    clearOpsHandoffIfNotTargeting('/accounts')
    expect(peekOpsHandoffTargetPath()).toBeNull()

    setOpsHandoff(
      { kind: 'pending_task', taskId: 'imgtask_wrong_route' },
      { nowMs: baseNow },
    )
    clearOpsHandoffIfNotTargeting('/gallery')
    expect(peekOpsHandoffTargetPath()).toBeNull()

    // 强制导航旁路（401 / 退出 / 改密）触发自动清空
    setOpsHandoff(
      { kind: 'gallery_task', taskId: 'imgtask_bypass', imageIndex: 0 },
      { nowMs: baseNow },
    )
    expect(peekOpsHandoffTargetPath()).toBe('/gallery')
    await runWithForcedNavigationBypass(() => undefined)
    expect(peekOpsHandoffTargetPath()).toBeNull()
    expect(
      consumeOpsHandoff('gallery_task', { nowMs: baseNow + 10 }),
    ).toBeNull()

    // 浏览器 pagehide 事件触发自动清空挂起交接
    setOpsHandoff(
      { kind: 'pending_task', taskId: 'imgtask_pagehide' },
      { nowMs: baseNow },
    )
    expect(peekOpsHandoffTargetPath()).toBe('/debug')
    window.dispatchEvent(new Event('pagehide'))
    expect(peekOpsHandoffTargetPath()).toBeNull()
    expect(
      consumeOpsHandoff('pending_task', { nowMs: baseNow + 10 }),
    ).toBeNull()
  })

  it('静态守卫：opsHandoff.ts 可执行代码严禁触碰 URL、history.state 或浏览器持久化存储', () => {
    const source = readFileSync(path.join(__dirname, 'opsHandoff.ts'), 'utf8')
    const codeOnly = source
      .replace(/\/\*[\s\S]*?\*\//g, '')
      .replace(/\/\/.*$/gm, '')
    for (const forbidden of [
      'localStorage',
      'sessionStorage',
      'history.state',
      'pushState',
      'replaceState',
      'window.location',
      'document.cookie',
    ]) {
      expect(
        codeOnly.includes(forbidden),
        `opsHandoff.ts 不得访问 ${forbidden}`,
      ).toBe(false)
    }
  })
})

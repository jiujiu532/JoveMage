import * as React from 'react'
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { render, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  ACTIVE_CONSOLE_NAV_REGISTRY,
  createConsoleNavRegistry,
  createFullV1ConsoleNavRegistry,
} from './navRegistry'
import { consumeOpsHandoff, setOpsHandoff } from './opsHandoff'
import {
  CONSOLE_HANDOFF_FLOWS,
  DEFAULT_CONSOLE_HANDOFF_TTL_MS,
  MAX_CONSOLE_HANDOFF_TTL_MS,
  applyConsoleReturnDomRestore,
  canTriggerConsoleHandoff,
  clearAllConsoleHandoffsAndReturnState,
  clearConsoleHandoffIfNotTargeting,
  consumeConsoleHandoff,
  consumeConsoleReturnSnapshot,
  hasPendingReturnSnapshot,
  publishConsoleHandoff,
  saveConsoleReturnSnapshot,
  setConsoleHandoffSessionEpochReader,
  useConsoleReturnRestore,
  type ConsoleHandoffPayload,
} from './consoleHandoff'

const __dirname = path.dirname(fileURLToPath(import.meta.url))

describe('C01 跨页内存交接与返回上下文协议（J01–J14 / A03）', () => {
  beforeEach(() => {
    clearAllConsoleHandoffsAndReturnState()
    setConsoleHandoffSessionEpochReader(null)
    document.body.innerHTML = ''
  })

  afterEach(() => {
    clearAllConsoleHandoffsAndReturnState()
    setConsoleHandoffSessionEpochReader(null)
    document.body.innerHTML = ''
  })

  it('完整覆盖 J01–J14 全部 14 条跨页流：发布带唯一 nonce，目标页一次消费即焚', () => {
    const fullRegistry = createFullV1ConsoleNavRegistry()
    expect(Object.keys(CONSOLE_HANDOFF_FLOWS)).toEqual([
      'J01',
      'J02',
      'J03',
      'J04',
      'J05',
      'J06',
      'J07',
      'J08',
      'J09',
      'J10',
      'J11',
      'J12',
      'J13',
      'J14',
    ])

    const samples: readonly ConsoleHandoffPayload[] = [
      { flowId: 'J01', callId: 'call_01', legacyTaskId: 'task_01' },
      { flowId: 'J02', taskId: 'task_pending_02' },
      { flowId: 'J03', callId: 'call_03', allowBoundedRecheck: true },
      { flowId: 'J04', accountId: 'acct_opaque_04' },
      { flowId: 'J05', operationId: 'op_batch_05' },
      { flowId: 'J06', keyId: 'key_stable_06' },
      { flowId: 'J07', targetType: 'api_key', targetId: 'key_stable_07' },
      { flowId: 'J08', callId: 'call_08', sourceKind: 'call' },
      { flowId: 'J09', rel: '2026-12-30/a.png', nodeId: 'wd-main' },
      { flowId: 'J10', operationId: 'op_sync_10' },
      { flowId: 'J11', taskId: 'task_gallery_11', imageIndex: 0 },
      { flowId: 'J12', taskId: 'task_pending_12' },
      {
        flowId: 'J13',
        targetType: 'pending_verification',
        targetId: 'task_pending_13',
      },
      { flowId: 'J14', operationId: 'op_restore_14' },
    ]

    const seenNonces = new Set<string>()
    const baseNow = 1_800_000_000_000

    for (const sample of samples) {
      const published = publishConsoleHandoff(sample, {
        registry: fullRegistry,
        sessionEpoch: 7,
        nowMs: baseNow,
      })
      expect(published, `${sample.flowId} 应成功发布`).not.toBeNull()
      expect(published!.flowId).toBe(sample.flowId)
      expect(published!.sessionEpoch).toBe(7)
      expect(published!.nonce).toBeTruthy()
      expect(seenNonces.has(published!.nonce)).toBe(false)
      seenNonces.add(published!.nonce)

      // 错误 nonce 与空字符串 nonce 均不得绕过校验
      expect(
        consumeConsoleHandoff([sample.flowId], {
          sessionEpoch: 7,
          nowMs: baseNow + 100,
          expectedNonce: 'wrong-nonce',
        }),
      ).toBeNull()
      expect(
        consumeConsoleHandoff([sample.flowId], {
          sessionEpoch: 7,
          nowMs: baseNow + 100,
          expectedNonce: '',
        }),
      ).toBeNull()

      // 匹配 flowId 与 nonce 消费一次即焚
      const consumed = consumeConsoleHandoff([sample.flowId], {
        sessionEpoch: 7,
        nowMs: baseNow + 100,
        expectedNonce: published!.nonce,
      })
      expect(consumed).not.toBeNull()
      expect(consumed!.payload).toEqual(sample)

      // 二次消费为空
      expect(
        consumeConsoleHandoff([sample.flowId], {
          sessionEpoch: 7,
          nowMs: baseNow + 120,
        }),
      ).toBeNull()
    }
  })

  it('可用性守卫：已开放目标（含 C03 的 /task-logs 与 C05 的 /storage/sync）可触发交接，未交付目标（如 pending 模拟态）禁止触发死跳转', () => {
    expect(canTriggerConsoleHandoff('J01', ACTIVE_CONSOLE_NAV_REGISTRY)).toBe(
      true,
    )
    expect(canTriggerConsoleHandoff('J02', ACTIVE_CONSOLE_NAV_REGISTRY)).toBe(
      true,
    )
    expect(canTriggerConsoleHandoff('J11', ACTIVE_CONSOLE_NAV_REGISTRY)).toBe(
      true,
    )
    // C03 开放 /task-logs 后，J05/J07/J10/J13/J14 目标页已就绪
    for (const opsFlow of ['J05', 'J07', 'J10', 'J13', 'J14'] as const) {
      expect(
        canTriggerConsoleHandoff(opsFlow, ACTIVE_CONSOLE_NAV_REGISTRY),
      ).toBe(true)
    }
    // C05 开放 /storage 与 /storage/sync 后，J09 目标页已就绪
    expect(canTriggerConsoleHandoff('J09', ACTIVE_CONSOLE_NAV_REGISTRY)).toBe(
      true,
    )
    expect(
      publishConsoleHandoff(
        { flowId: 'J09', rel: '2026-01/a.png', nodeId: 'wd-main' },
        { registry: ACTIVE_CONSOLE_NAV_REGISTRY, sessionEpoch: 1 },
      ),
    ).not.toBeNull()
    clearAllConsoleHandoffsAndReturnState()

    // 若注册表将 storage 或 operations 置为 pending，仍严格阻断 J09 / J05 等死跳转
    const pendingStorageRegistry = createConsoleNavRegistry({
      availabilityOverrides: { storage: 'pending' },
    })
    expect(canTriggerConsoleHandoff('J09', pendingStorageRegistry)).toBe(false)
    expect(
      publishConsoleHandoff(
        { flowId: 'J09', rel: '2026-01/a.png' },
        { registry: pendingStorageRegistry, sessionEpoch: 1 },
      ),
    ).toBeNull()

    const pendingOpsRegistry = createConsoleNavRegistry({
      availabilityOverrides: { operations: 'pending' },
    })
    expect(canTriggerConsoleHandoff('J05', pendingOpsRegistry)).toBe(false)
    expect(
      publishConsoleHandoff(
        { flowId: 'J05', operationId: 'op_1' },
        { registry: pendingOpsRegistry, sessionEpoch: 1 },
      ),
    ).toBeNull()
  })

  it('拒绝邮箱、明文凭据、路径穿越与超长载荷进入内存交接', () => {
    const full = createFullV1ConsoleNavRegistry()

    // J04 禁止使用邮箱模糊搜索充当不透明账号 ID
    expect(
      publishConsoleHandoff(
        { flowId: 'J04', accountId: 'ops@example.com' },
        { registry: full, sessionEpoch: 1 },
      ),
    ).toBeNull()

    // J07 禁止传递密钥明文或 JWT
    expect(
      publishConsoleHandoff(
        {
          flowId: 'J07',
          targetType: 'api_key',
          targetId: 'jm_live_secret_plain',
        },
        { registry: full, sessionEpoch: 1 },
      ),
    ).toBeNull()

    // J09 禁止 rel 路径穿越、点段、双斜杠与尾斜杠
    for (const badRel of [
      '../secrets/config.json',
      '.',
      './a.png',
      'a/./b.png',
      'a//b.png',
      '2026-12-30/',
    ]) {
      expect(
        publishConsoleHandoff(
          { flowId: 'J09', rel: badRel },
          { registry: full, sessionEpoch: 1 },
        ),
        `应拒绝非法 rel: ${badRel}`,
      ).toBeNull()
    }
  })

  it('C2 单槽互操作：publishConsoleHandoff 与 opsHandoff 共享唯一内存槽且互斥覆盖', () => {
    const baseNow = 1_800_000_000_000
    // 1. 通过统一协议发布 J11 -> opsHandoff 消费 gallery_task
    const pubJ11 = publishConsoleHandoff(
      { flowId: 'J11', taskId: 'task_bridge_01', imageIndex: 2 },
      { sessionEpoch: 3, nowMs: baseNow },
    )
    expect(pubJ11).not.toBeNull()
    expect(
      consumeOpsHandoff('gallery_task', 3, { nowMs: baseNow + 50 }),
    ).toEqual({
      kind: 'gallery_task',
      taskId: 'task_bridge_01',
      imageIndex: 2,
    })

    // 2. 通过 opsHandoff 发布 pending_task -> 统一协议可消费 J12，且发布 J02 互斥覆盖旧槽
    expect(
      setOpsHandoff(
        { kind: 'pending_task', taskId: 'task_bridge_02' },
        { sessionEpoch: 3, nowMs: baseNow },
      ),
    ).toBe(true)
    const pubJ02 = publishConsoleHandoff(
      { flowId: 'J02', taskId: 'task_bridge_03' },
      { sessionEpoch: 3, nowMs: baseNow + 10 },
    )
    expect(pubJ02).not.toBeNull()
    expect(
      consumeOpsHandoff('pending_task', 3, { nowMs: baseNow + 50 }),
    ).toEqual({
      kind: 'pending_task',
      taskId: 'task_bridge_03',
    })
  })

  it('TTL 过期、会话换代、非目标路径导航、强制旁路（登出/401/改密/J14 恢复）与 pagehide 均立即清空状态', async () => {
    const full = createFullV1ConsoleNavRegistry()
    const baseNow = 1_800_000_000_000
    let epoch = 4
    setConsoleHandoffSessionEpochReader(() => epoch)

    // 1. 默认 15s 超时与 60s 上限钳位
    publishConsoleHandoff(
      { flowId: 'J03', callId: 'call_ttl' },
      { registry: full, nowMs: baseNow },
    )
    expect(
      consumeConsoleHandoff(['J03'], {
        nowMs: baseNow + DEFAULT_CONSOLE_HANDOFF_TTL_MS + 1,
      }),
    ).toBeNull()

    publishConsoleHandoff(
      { flowId: 'J03', callId: 'call_clamp' },
      { registry: full, nowMs: baseNow, ttlMs: 999_999 },
    )
    expect(
      consumeConsoleHandoff(['J03'], {
        nowMs: baseNow + MAX_CONSOLE_HANDOFF_TTL_MS + 1,
      }),
    ).toBeNull()

    // 2. 会话换代（例如 J14 恢复或重新登录）立即隔离旧交接与旧返回快照
    publishConsoleHandoff(
      { flowId: 'J14', operationId: 'op_restore_epoch4' },
      { registry: full, nowMs: baseNow },
    )
    saveConsoleReturnSnapshot(
      '/backups',
      { filters: { status: 'all' }, page: 2, scrollTop: 320 },
      { nowMs: baseNow },
    )
    epoch = 5
    expect(consumeConsoleHandoff(['J14'], { nowMs: baseNow + 10 })).toBeNull()
    expect(
      hasPendingReturnSnapshot('/backups', { nowMs: baseNow + 10 }),
    ).toBe(false)
    expect(
      consumeConsoleReturnSnapshot('/backups', { nowMs: baseNow + 10 }),
    ).toBeNull()

    // 3. 导航偏离目标路径清空挂起交接
    publishConsoleHandoff(
      { flowId: 'J11', taskId: 'task_g1', imageIndex: 1 },
      { registry: full, nowMs: baseNow },
    )
    clearConsoleHandoffIfNotTargeting('/accounts')
    expect(consumeConsoleHandoff(['J11'], { nowMs: baseNow + 10 })).toBeNull()

    // 4. 强制导航旁路与 pagehide 同时清空交接与全部返回快照
    publishConsoleHandoff(
      { flowId: 'J01', callId: 'call_bypass' },
      { registry: full, nowMs: baseNow },
    )
    saveConsoleReturnSnapshot(
      '/accounts',
      { page: 2, scrollTop: 240, focusTargetId: 'row-acct-2' },
      { nowMs: baseNow },
    )
    await runWithForcedNavigationBypass(() => undefined)
    expect(consumeConsoleHandoff(['J01'], { nowMs: baseNow + 10 })).toBeNull()
    expect(
      consumeConsoleReturnSnapshot('/accounts', { nowMs: baseNow + 10 }),
    ).toBeNull()

    saveConsoleReturnSnapshot(
      '/',
      { scrollTop: 180, focusTargetId: 'recent-op-1' },
      { nowMs: baseNow },
    )
    window.dispatchEvent(new Event('pagehide'))
    expect(consumeConsoleReturnSnapshot('/', { nowMs: baseNow + 10 })).toBeNull()
  })

  it('返回上下文快照保留筛选/分页/滚动/焦点，剥离过期勾选与敏感键，目标消失时安全回焦页标题', () => {
    const baseNow = 1_800_000_000_000
    const saved = saveConsoleReturnSnapshot(
      '/accounts',
      {
        filters: {
          channel: 'chatgpt',
          status: 'limited',
          selectedIds: ['acct-1', 'acct-2'],
          selectedRowIds: ['row-1'],
          checkedIds: ['row-2'],
          confirmOpen: true,
          deleteConfirmOpen: true,
          resolution_token: 'secret-rtok',
          accessToken: 'plain-at',
          refreshToken: 'plain-rt',
          sessionToken: 'plain-st',
          apiKey: 'plain-key',
          csrfToken: 'plain-csrf',
          email: 'ops@example.com',
          proxyUrl: 'http://user:pass@10.0.0.1:8080',
          password: 'secret-password',
          rawToken: 'eyJhbGciOiJIUzI1NiJ9.payload.sig',
          safeKeyWithEmailValue: 'ops@example.com',
          safeKeyWithProxyCred: 'http://u:p@127.0.0.1:8080',
          ['__proto__']: { polluted: true },
          constructor: 'bad',
        },
        page: 2,
        pageSize: 50,
        scrollTop: 420,
        scrollContainerSelector: '[data-slot="app-canvas"]',
        focusTargetId: 'btn-acct-row-2',
      },
      { sessionEpoch: 3, nowMs: baseNow },
    )

    expect(saved).not.toBeNull()
    expect(saved!.filters).toEqual({
      channel: 'chatgpt',
      status: 'limited',
    })
    expect(Object.keys(saved!.filters).sort()).toEqual(['channel', 'status'])
    expect(({} as Record<string, unknown>).polluted).toBeUndefined()

    // 构造 DOM：存在滚动容器与原触发按钮 -> 精准恢复滚动与焦点
    document.body.innerHTML = `
      <main data-slot="app-canvas">
        <h1 id="console-page-heading" tabindex="-1">账号管理</h1>
        <button id="btn-acct-row-2" type="button">查看请求</button>
      </main>
    `
    const restored = consumeConsoleReturnSnapshot('/accounts', {
      sessionEpoch: 3,
      nowMs: baseNow + 500,
    })
    expect(restored?.page).toBe(2)
    expect(restored?.pageSize).toBe(50)
    const domResult = applyConsoleReturnDomRestore(restored!)
    expect(domResult).toEqual({
      scrollRestored: true,
      focusRestoredTo: 'target',
    })
    expect(
      document.querySelector<HTMLElement>('[data-slot="app-canvas"]')!.scrollTop,
    ).toBe(420)
    expect(document.activeElement?.id).toBe('btn-acct-row-2')

    // 原触发元素已消失（目标被删除或换页）-> 安全回焦 #console-page-heading，不串条、不丢焦点
    document.body.innerHTML = `
      <main data-slot="app-canvas">
        <h1 id="console-page-heading" tabindex="-1">账号管理</h1>
      </main>
    `
    const fallbackResult = applyConsoleReturnDomRestore({
      scrollTop: 150,
      scrollContainerSelector: '[data-slot="app-canvas"]',
      focusTargetId: 'deleted-row-button',
    })
    expect(fallbackResult).toEqual({
      scrollRestored: true,
      focusRestoredTo: 'heading',
    })
    expect(document.activeElement?.id).toBe('console-page-heading')

    // 原触发元素被禁用无法获得焦点 -> 自动回焦 #console-page-heading
    document.body.innerHTML = `
      <main data-slot="app-canvas">
        <h1 id="console-page-heading" tabindex="-1">账号管理</h1>
        <button id="disabled-row-btn" type="button" disabled>已禁用</button>
      </main>
    `
    const disabledFallback = applyConsoleReturnDomRestore({
      scrollTop: 220,
      scrollContainerSelector: '[data-slot="app-canvas"]',
      focusTargetId: 'disabled-row-btn',
    })
    expect(disabledFallback).toEqual({
      scrollRestored: true,
      focusRestoredTo: 'heading',
    })
    expect(document.activeElement?.id).toBe('console-page-heading')
  })

  it('C1 StrictMode 与两阶段恢复：分页源第 2 页中段返回时不被 StrictMode 清空或 PageCanvas 抢先归零', async () => {
    saveConsoleReturnSnapshot(
      '/accounts',
      {
        filters: { channel: 'chatgpt' },
        page: 2,
        pageSize: 50,
        scrollTop: 380,
        scrollContainerSelector: '[data-slot="app-canvas"]',
        focusTargetId: 'page2-row-btn',
      },
      { sessionEpoch: 9 },
    )

    function PaginatedReturnHarness() {
      const [page, setPage] = React.useState(1)
      const [channel, setChannel] = React.useState('all')
      const canvasRef = React.useRef<HTMLElement>(null)

      // 模拟 PageCanvas 在 StrictMode 下重复执行 useLayoutEffect
      React.useLayoutEffect(() => {
        if (
          canvasRef.current &&
          !hasPendingReturnSnapshot('/accounts', { sessionEpoch: 9 })
        ) {
          canvasRef.current.scrollTop = 0
        }
      }, [])

      useConsoleReturnRestore('/accounts', {
        sessionEpoch: 9,
        ready: true,
        domReady: page === 2,
        onRestoreSnapshot: (snap) => {
          if (snap.page) setPage(snap.page)
          if (typeof snap.filters.channel === 'string') {
            setChannel(snap.filters.channel)
          }
        },
      })

      return React.createElement(
        'main',
        { ref: canvasRef, 'data-slot': 'app-canvas' },
        React.createElement(
          'h1',
          { id: 'console-page-heading', tabIndex: -1 },
          '账号管理',
        ),
        React.createElement(
          'span',
          { 'data-testid': 'state' },
          `${channel}:p${page}`,
        ),
        page === 2
          ? React.createElement(
              'button',
              { id: 'page2-row-btn', type: 'button' },
              '第 2 页目标行',
            )
          : React.createElement(
              'button',
              { id: 'page1-row-btn', type: 'button' },
              '第 1 页行',
            ),
      )
    }

    const { getByTestId } = render(
      React.createElement(
        React.StrictMode,
        null,
        React.createElement(PaginatedReturnHarness),
      ),
    )

    await waitFor(() => {
      expect(getByTestId('state').textContent).toBe('chatgpt:p2')
      expect(document.activeElement?.id).toBe('page2-row-btn')
      expect(
        document.querySelector<HTMLElement>('[data-slot="app-canvas"]')!
          .scrollTop,
      ).toBe(380)
    })
  })

  it('静态安全守卫：consoleHandoff.ts 严禁读写浏览器持久化存储、URL 或 history.state', () => {
    const source = readFileSync(
      path.join(__dirname, 'consoleHandoff.ts'),
      'utf8',
    )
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
        `consoleHandoff.ts 不得访问 ${forbidden}`,
      ).toBe(false)
    }
  })
})

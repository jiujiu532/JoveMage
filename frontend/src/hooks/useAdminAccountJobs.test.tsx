import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type {
  AdminOperationHeader,
  AdminOperationListResult,
  AuthSession,
  ConsoleAuthService,
  ConsoleDataSource,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  HIDDEN_POLL_INTERVAL_MS,
  MAX_INITIAL_LOAD_RETRIES,
  VISIBLE_POLL_INTERVAL_MS,
  formatAccountJobReasonLabel,
  mergeAdminOperationHeader,
  useAdminAccountJobs,
} from './useAdminAccountJobs'

function makeOperation(
  overrides: Partial<AdminOperationHeader> & { operationId: string },
): AdminOperationHeader {
  return {
    seqId: 1,
    kind: 'batch_job',
    module: 'accounts',
    action: 'probe',
    scopeKind: 'filter',
    scopeDigest: 'digest-1',
    targetType: 'account_batch',
    targetId: 'grp-a',
    targetLabel: 'A 组',
    actorType: 'admin',
    actorId: 'admin',
    sourceIp: '127.0.0.1',
    status: 'running',
    summary: '按筛选更新额度',
    canCancel: true,
    cancelRequested: false,
    counts: {
      total: 100,
      queued: 80,
      running: 5,
      succeeded: 15,
      skipped: 0,
      failed: 0,
      cancelled: 0,
      unknown: 0,
    },
    revision: 1,
    instanceGeneration: 1,
    createdAtMs: 1735600000000,
    updatedAtMs: 1735600005000,
    ...overrides,
  }
}

function makeListResult(
  items: AdminOperationHeader[],
): AdminOperationListResult {
  const active = items.filter(
    (op) =>
      op.status === 'queued' ||
      op.status === 'running' ||
      op.status === 'cancel_requested',
  ).length
  return {
    asOf: 1735600010000,
    consoleGeneration: 1,
    items,
    page: 1,
    pageSize: 20,
    total: items.length,
    summary: {
      total: items.length,
      active,
      queued: items.filter((op) => op.status === 'queued').length,
      running: items.filter((op) => op.status === 'running').length,
      cancelRequested: items.filter((op) => op.status === 'cancel_requested')
        .length,
      succeeded: items.filter((op) => op.status === 'succeeded').length,
      partial: 0,
      failed: 0,
      cancelled: 0,
      interrupted: 0,
      rejected: 0,
      uncertain: 0,
    },
  }
}

function createAuthController(initialEpoch = 1) {
  let session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: initialEpoch,
    displayName: '管理员',
    version: '1.0.0',
    setup: { state: 'installed', database: null },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
  }
  const listeners = new Set<() => void>()
  const emit = () => listeners.forEach((fn) => fn())
  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: (listener) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    initialize: async () => session,
    recheckSetup: async () => session,
    recheckSession: async () => session,
    login: async () => session,
    logout: async () => ({ status: 'logged_out' }),
  }
  return {
    auth,
    bumpEpoch: () => {
      session = { ...session, sessionEpoch: session.sessionEpoch + 1 }
      emit()
    },
  }
}

function createJobDataSource(overrides?: Partial<ConsoleDataSource>) {
  const defaultList = vi.fn(async () => makeListResult([]))
  const defaultCancel = vi.fn(async (id: string) => ({
    operation: makeOperation({
      operationId: id,
      status: 'cancel_requested',
      cancelRequested: true,
      revision: 99,
    }),
  }))

  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: async () => {
      throw new Error('unused')
    },
    getChannelCatalog: async () => {
      throw new Error('unused')
    },
    getOverviewCalls: async () => {
      throw new Error('unused')
    },
    listAccounts: async () => {
      throw new Error('unused')
    },
    listAdminOperations: defaultList,
    cancelAdminOperation: defaultCancel,
    ...overrides,
  }

  return {
    dataSource,
    listAdminOperations: dataSource.listAdminOperations!,
    cancelAdminOperation: dataSource.cancelAdminOperation!,
  }
}

describe('useAdminAccountJobs 共享多批次缓存与可见性感知轮询器', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    Object.defineProperty(document, 'visibilityState', {
      value: 'visible',
      configurable: true,
    })
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('mergeAdminOperationHeader 严格保证 revision 单调不回退且终态不倒退回活跃态', () => {
    const rev5 = makeOperation({
      operationId: 'op-1',
      revision: 5,
      status: 'running',
      counts: {
        total: 100,
        queued: 40,
        running: 10,
        succeeded: 50,
        skipped: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
    })
    const staleRev3 = makeOperation({
      operationId: 'op-1',
      revision: 3,
      status: 'running',
      counts: {
        total: 100,
        queued: 80,
        running: 10,
        succeeded: 10,
        skipped: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
    })
    expect(mergeAdminOperationHeader(rev5, staleRev3)).toBe(rev5)

    const terminalRev5 = makeOperation({
      operationId: 'op-1',
      revision: 5,
      status: 'succeeded',
      canCancel: false,
      counts: {
        total: 100,
        queued: 0,
        running: 0,
        succeeded: 100,
        skipped: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
    })
    expect(mergeAdminOperationHeader(terminalRev5, rev5)).toBe(terminalRev5)
  })

  it('挂载自动重连活跃作业；多批次并发按可见性 1500ms / 6000ms 轮询；全部终态后停表、标未读并合并触发单次静默刷新', async () => {
    const authCtrl = createAuthController(1)
    let pollStep = 0
    const onAnyJobFinished = vi.fn()

    const { dataSource, listAdminOperations, cancelAdminOperation } =
      createJobDataSource({
        listAdminOperations: vi.fn(async () => {
          pollStep += 1
          if (pollStep === 1) {
            // 首次加载（刷新页面重连）返回 3 个并发批次（A 更新额度、A 刷新凭据、P 更新额度）
            return makeListResult([
              makeOperation({
                operationId: 'op-a-probe',
                action: 'probe',
                status: 'running',
                revision: 2,
                createdAtMs: 1735600003000,
              }),
              makeOperation({
                operationId: 'op-a-refresh',
                action: 'refresh',
                status: 'queued',
                revision: 1,
                createdAtMs: 1735600002000,
              }),
              makeOperation({
                operationId: 'op-p-probe',
                action: 'probe',
                status: 'running',
                revision: 2,
                createdAtMs: 1735600001000,
              }),
            ])
          }
          if (pollStep === 2) {
            // 模拟乱序旧回包（op-a-probe revision=1 < 2 必须被丢弃）+ op-p-probe 完成
            return makeListResult([
              makeOperation({
                operationId: 'op-a-probe',
                action: 'probe',
                status: 'running',
                revision: 1,
                counts: {
                  total: 100,
                  queued: 99,
                  running: 1,
                  succeeded: 0,
                  skipped: 0,
                  failed: 0,
                  cancelled: 0,
                  unknown: 0,
                },
              }),
              makeOperation({
                operationId: 'op-a-refresh',
                action: 'refresh',
                status: 'running',
                revision: 2,
              }),
              makeOperation({
                operationId: 'op-p-probe',
                action: 'probe',
                status: 'succeeded',
                canCancel: false,
                revision: 4,
                counts: {
                  total: 100,
                  queued: 0,
                  running: 0,
                  succeeded: 100,
                  skipped: 0,
                  failed: 0,
                  cancelled: 0,
                  unknown: 0,
                },
              }),
            ])
          }
          // 第 3 次轮询：剩余两个批次同批进入终态 -> 应合并触发单次刷新回调并立即停表
          return makeListResult([
            makeOperation({
              operationId: 'op-a-probe',
              action: 'probe',
              status: 'succeeded',
              canCancel: false,
              revision: 5,
            }),
            makeOperation({
              operationId: 'op-a-refresh',
              action: 'refresh',
              status: 'partial',
              canCancel: false,
              revision: 5,
            }),
            makeOperation({
              operationId: 'op-p-probe',
              action: 'probe',
              status: 'succeeded',
              canCancel: false,
              revision: 4,
            }),
          ])
        }),
      })

    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <ConsoleServicesProvider value={{ auth: authCtrl.auth, dataSource }}>
        {children}
      </ConsoleServicesProvider>
    )

    const { result, unmount } = renderHook(
      () => useAdminAccountJobs({ onAnyJobFinished }),
      { wrapper },
    )

    // 1. 挂载自动拉取 module=accounts
    await act(async () => {
      await Promise.resolve()
    })
    expect(listAdminOperations).toHaveBeenCalledTimes(1)
    expect(listAdminOperations).toHaveBeenCalledWith(
      { module: 'accounts', page: 1, pageSize: 20 },
      expect.any(AbortSignal),
    )
    expect(result.current.activeCount).toBe(3)
    expect(result.current.unreadCount).toBe(0)

    // 2. 前台 1500ms 触发第 2 次轮询：乱序旧 revision 被忽略，op-p-probe 终态标未读并触发 1 次刷新
    await act(async () => {
      await vi.advanceTimersByTimeAsync(VISIBLE_POLL_INTERVAL_MS)
    })
    expect(listAdminOperations).toHaveBeenCalledTimes(2)
    const aProbeAfterStale = result.current.operations.find(
      (op) => op.operationId === 'op-a-probe',
    )
    expect(aProbeAfterStale?.revision).toBe(2)
    expect(aProbeAfterStale?.counts.succeeded).toBe(15)
    expect(result.current.activeCount).toBe(2)
    expect(result.current.unreadIds.has('op-p-probe')).toBe(true)
    expect(onAnyJobFinished).toHaveBeenCalledTimes(1)

    // 3. 切入后台标签页 -> 轮询间隔降速至 6000ms（1500ms 内不再发请求）
    Object.defineProperty(document, 'visibilityState', {
      value: 'hidden',
      configurable: true,
    })
    await act(async () => {
      document.dispatchEvent(new Event('visibilitychange'))
      await vi.advanceTimersByTimeAsync(VISIBLE_POLL_INTERVAL_MS)
    })
    expect(listAdminOperations).toHaveBeenCalledTimes(2)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(
        HIDDEN_POLL_INTERVAL_MS - VISIBLE_POLL_INTERVAL_MS,
      )
    })
    expect(listAdminOperations).toHaveBeenCalledTimes(3)
    expect(result.current.activeCount).toBe(0)
    // 两个批次同一轮询完成 -> 合并触发单次静默刷新（累计共 2 次，而非 3 次）
    expect(onAnyJobFinished).toHaveBeenCalledTimes(2)
    expect(result.current.unreadCount).toBe(3)

    // 4. 全部进入终态后立即停表：继续推进 30 秒 0 新增请求
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000)
    })
    expect(listAdminOperations).toHaveBeenCalledTimes(3)

    // 5. 卸载绝不调用 cancelAdminOperation
    unmount()
    expect(cancelAdminOperation).not.toHaveBeenCalled()
  })

  it('强制导航旁路、sessionEpoch 切换与 pagehide 立即清空本地缓存且绝不取消后端任务', async () => {
    const authCtrl = createAuthController(1)
    const { dataSource, cancelAdminOperation } = createJobDataSource()

    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <ConsoleServicesProvider value={{ auth: authCtrl.auth, dataSource }}>
        {children}
      </ConsoleServicesProvider>
    )

    const { result } = renderHook(
      () => useAdminAccountJobs({ autoLoad: false }),
      { wrapper },
    )

    act(() => {
      result.current.trackOperation(
        makeOperation({ operationId: 'op-live-1', status: 'running' }),
      )
    })
    expect(result.current.operations).toHaveLength(1)

    // 强制旁路（401 / 登出 / 改密）立即清空本地缓存，0 次 cancel 调用
    await act(async () => {
      await runWithForcedNavigationBypass(() => {})
    })
    expect(result.current.operations).toHaveLength(0)
    expect(cancelAdminOperation).not.toHaveBeenCalled()

    // 重新登记后触发 pagehide -> 立即清缓存且 0 次 cancel
    act(() => {
      result.current.trackOperation(
        makeOperation({ operationId: 'op-live-2', status: 'running' }),
      )
    })
    expect(result.current.operations).toHaveLength(1)

    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })
    expect(result.current.operations).toHaveLength(0)
    expect(cancelAdminOperation).not.toHaveBeenCalled()

    // 重新登记后切换 sessionEpoch -> 立即清缓存且 0 次 cancel
    act(() => {
      result.current.trackOperation(
        makeOperation({ operationId: 'op-live-3', status: 'running' }),
      )
    })
    expect(result.current.operations).toHaveLength(1)

    act(() => {
      authCtrl.bumpEpoch()
    })
    expect(result.current.operations).toHaveLength(0)
    expect(cancelAdminOperation).not.toHaveBeenCalled()
  })

  it('W6：零变更轮询不触发订阅者空重渲染', async () => {
    const authCtrl = createAuthController(1)
    const staticOp = makeOperation({
      operationId: 'op-static-1',
      status: 'running',
      revision: 3,
      updatedAtMs: 1735600005000,
    })
    const { dataSource, listAdminOperations } = createJobDataSource({
      listAdminOperations: vi.fn(async () => makeListResult([staticOp])),
    })

    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <ConsoleServicesProvider value={{ auth: authCtrl.auth, dataSource }}>
        {children}
      </ConsoleServicesProvider>
    )

    let renderCount = 0
    const { result } = renderHook(
      () => {
        renderCount += 1
        return useAdminAccountJobs()
      },
      { wrapper },
    )

    await act(async () => {
      await Promise.resolve()
    })
    expect(listAdminOperations).toHaveBeenCalledTimes(1)
    expect(result.current.operations).toHaveLength(1)
    const rendersAfterInitial = renderCount

    // 后续连续 3 次 1.5s 轮询均返回完全一致的 revision/状态 -> 0 次额外重渲染
    await act(async () => {
      await vi.advanceTimersByTimeAsync(VISIBLE_POLL_INTERVAL_MS * 3)
    })
    expect(listAdminOperations).toHaveBeenCalledTimes(4)
    expect(renderCount).toBe(rendersAfterInitial)
  })

  it('W7：首次加载失败按有界退避最多自动重试 3 次，暴露 lastPollError，手动 refreshNow 可恢复', async () => {
    const authCtrl = createAuthController(1)
    let shouldFail = true
    const { dataSource, listAdminOperations } = createJobDataSource({
      listAdminOperations: vi.fn(async () => {
        if (shouldFail) {
          throw new Error('后端暂不可用 (503)')
        }
        return makeListResult([
          makeOperation({
            operationId: 'op-recovered',
            status: 'succeeded',
            canCancel: false,
            revision: 2,
          }),
        ])
      }),
    })

    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <ConsoleServicesProvider value={{ auth: authCtrl.auth, dataSource }}>
        {children}
      </ConsoleServicesProvider>
    )

    const { result } = renderHook(() => useAdminAccountJobs(), { wrapper })

    await act(async () => {
      await Promise.resolve()
    })
    expect(listAdminOperations).toHaveBeenCalledTimes(1)
    expect(result.current.lastPollError).toContain('后端暂不可用')

    // 推进充足时间，验证按有界退避最多自动重试 MAX_INITIAL_LOAD_RETRIES (3) 次（总计 4 次）后停表
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000)
    })
    expect(listAdminOperations).toHaveBeenCalledTimes(
      1 + MAX_INITIAL_LOAD_RETRIES,
    )
    expect(result.current.lastPollError).toContain('后端暂不可用')

    // 恢复后端后手动 refreshNow 成功并清空 lastPollError
    shouldFail = false
    await act(async () => {
      await result.current.refreshNow()
    })
    expect(result.current.lastPollError).toBeNull()
    expect(result.current.operations).toHaveLength(1)
    expect(result.current.operations[0]?.operationId).toBe('op-recovered')
  })

  it('W8：离页卸载后在其他路由触发强制旁路仍清零缓存；BFCache pageshow(persisted) 按最新 sessionEpoch 重拉列表', async () => {
    const authCtrl = createAuthController(1)
    const { dataSource, listAdminOperations, cancelAdminOperation } =
      createJobDataSource({
        listAdminOperations: vi.fn(async () =>
          makeListResult([
            makeOperation({
              operationId: 'op-bfcache-1',
              status: 'running',
              revision: 2,
            }),
          ]),
        ),
      })

    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <ConsoleServicesProvider value={{ auth: authCtrl.auth, dataSource }}>
        {children}
      </ConsoleServicesProvider>
    )

    // 1. 挂载缓存活跃任务后卸载（模拟导航至 /monitor）
    const firstMount = renderHook(
      () => useAdminAccountJobs({ autoLoad: false }),
      { wrapper },
    )
    act(() => {
      firstMount.result.current.trackOperation(
        makeOperation({ operationId: 'op-cross-route', status: 'running' }),
      )
    })
    expect(firstMount.result.current.operations).toHaveLength(1)
    firstMount.unmount()

    // 在无订阅者挂载的情况下触发强制导航旁路（如 /monitor 发生 401/登出）
    await act(async () => {
      await runWithForcedNavigationBypass(() => {})
    })
    expect(cancelAdminOperation).not.toHaveBeenCalled()

    // 回到 /accounts 重新挂载（autoLoad: false 不拉取）-> 旧缓存必须已清零
    const secondMount = renderHook(
      () => useAdminAccountJobs({ autoLoad: false }),
      { wrapper },
    )
    expect(secondMount.result.current.operations).toHaveLength(0)
    secondMount.unmount()

    // 2. BFCache：pagehide 清空缓存后，pageshow(persisted=true) 若仍已认证则重拉 GET /api/admin-operations
    const bfMount = renderHook(() => useAdminAccountJobs({ autoLoad: true }), {
      wrapper,
    })
    await act(async () => {
      await Promise.resolve()
    })
    expect(listAdminOperations).toHaveBeenCalledTimes(1)
    expect(bfMount.result.current.operations).toHaveLength(1)

    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })
    expect(bfMount.result.current.operations).toHaveLength(0)

    const persistedShow = new Event('pageshow')
    Object.defineProperty(persistedShow, 'persisted', {
      value: true,
      configurable: true,
    })
    await act(async () => {
      window.dispatchEvent(persistedShow)
      await Promise.resolve()
    })
    expect(listAdminOperations).toHaveBeenCalledTimes(2)
    expect(bfMount.result.current.operations).toHaveLength(1)
    expect(bfMount.result.current.operations[0]?.operationId).toBe(
      'op-bfcache-1',
    )
    bfMount.unmount()
  })

  it('W9：formatAccountJobReasonLabel 覆盖全部 12 项后端实际 reason_code 中文映射', () => {
    const cases: Array<[string, string]> = [
      ['cancelled_by_admin', '已被管理员停止'],
      ['cancelled_in_flight', '在途执行完成前收到停止请求'],
      ['process_interrupted', '服务进程重启中断'],
      ['paused_for_maintenance', '因系统维护暂停'],
      ['stale_credential_conflict', '凭据已被其他操作更新（跳过防覆盖）'],
      ['account_deleted', '目标账号已被删除'],
      ['quota_exhausted', '账号额度已耗尽'],
      ['credential_invalid', '账号凭据已失效'],
      ['upstream_unreachable', '上游服务不可达'],
      ['all_skipped', '全部目标均已跳过'],
      ['partial_failure', '部分目标执行失败'],
      ['all_failed', '全部目标均执行失败'],
    ]
    for (const [code, expected] of cases) {
      expect(formatAccountJobReasonLabel(code)).toBe(expected)
    }
  })
})

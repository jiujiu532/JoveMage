import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type {
  AdminOperationHeader,
  AdminOperationItemsResult,
  AuthSession,
  ConsoleAuthService,
  ConsoleDataSource,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import { TooltipProvider } from '@/components/ui/tooltip'
import { AdminOperationDrawer } from './AdminOperationDrawer'

function makeHeader(
  overrides: Partial<AdminOperationHeader> & { operationId: string },
): AdminOperationHeader {
  return {
    seqId: 1,
    kind: 'batch_job',
    module: 'accounts',
    action: 'probe',
    scopeKind: 'filter',
    scopeDigest: 'digest-a',
    targetType: 'account_batch',
    targetId: 'grp-a',
    targetLabel: 'A 组',
    actorType: 'admin',
    actorId: 'admin',
    sourceIp: '127.0.0.1',
    status: 'running',
    summary: '按筛选更新额度（10000 个）',
    canCancel: true,
    cancelRequested: false,
    counts: {
      total: 10000,
      queued: 9000,
      running: 50,
      succeeded: 900,
      skipped: 30,
      failed: 15,
      cancelled: 3,
      unknown: 2,
    },
    revision: 12,
    instanceGeneration: 1,
    createdAtMs: 1735600000000,
    updatedAtMs: 1735600012000,
    ...overrides,
  }
}

function createAuth(): ConsoleAuthService {
  const session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: 1,
    displayName: '管理员',
    version: '1.0.0',
    setup: { state: 'installed', database: null },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
  }
  return {
    getSession: () => session,
    subscribe: () => () => {},
    initialize: async () => session,
    recheckSetup: async () => session,
    recheckSession: async () => session,
    login: async () => session,
    logout: async () => ({ status: 'logged_out' }),
  }
}

describe('AdminOperationDrawer 共享多批次任务抽屉', () => {
  it('支持多批次切换、展示守恒计数与一万目标有界分页（50 条/页）、仅看异常筛选、确认停止且关闭抽屉绝不取消，C02 无死链', async () => {
    const user = userEvent.setup()
    const opA = makeHeader({
      operationId: 'op-10k-probe',
      action: 'probe',
      status: 'running',
    })
    const opB = makeHeader({
      operationId: 'op-done-refresh',
      action: 'refresh',
      status: 'succeeded',
      canCancel: false,
      summary: '刷新凭据（10 个）',
      counts: {
        total: 10,
        queued: 0,
        running: 0,
        succeeded: 10,
        skipped: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
      revision: 3,
    })

    const listAdminOperationItems = vi.fn(
      async (
        opId: string,
        query?: { onlyAbnormal?: boolean; page?: number; pageSize?: number },
      ): Promise<AdminOperationItemsResult> => {
        if (opId === 'op-10k-probe' && query?.onlyAbnormal) {
          return {
            operationId: opId,
            revision: 12,
            counts: opA.counts,
            items: [
              {
                seqId: 101,
                operationId: opId,
                targetIndex: 14,
                targetType: 'account',
                targetId: 'acc-fail-15',
                targetLabel: 'fail15@example.test',
                status: 'failed',
                attemptCount: 1,
                reasonCode: 'proxy_unavailable',
                errorMessage: '强制代理不可达',
                updatedAtMs: 1735600011000,
              },
            ],
            total: 50,
            page: query.page ?? 1,
            pageSize: 50,
          }
        }
        return {
          operationId: opId,
          revision: opId === opA.operationId ? 12 : 3,
          counts: opId === opA.operationId ? opA.counts : opB.counts,
          items: Array.from({ length: opId === opA.operationId ? 50 : 2 }, (_, idx) => ({
            seqId: idx + 1,
            operationId: opId,
            targetIndex: ((query?.page ?? 1) - 1) * 50 + idx,
            targetType: 'account',
            targetId: `acc-${idx + 1}`,
            targetLabel: `user${idx + 1}@example.test`,
            status: 'succeeded' as const,
            attemptCount: 1,
            updatedAtMs: 1735600010000,
          })),
          total: opId === opA.operationId ? 10000 : 10,
          page: query?.page ?? 1,
          pageSize: 50,
        }
      },
    )

    const cancelAdminOperation = vi.fn(async (opId: string) => ({
      operation: {
        ...opA,
        operationId: opId,
        status: 'cancel_requested' as const,
        cancelRequested: true,
        revision: 13,
      },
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
      listAdminOperationItems,
      cancelAdminOperation,
    }

    const onOpenChange = vi.fn()
    const onSelectOperation = vi.fn()
    const onOperationUpdated = vi.fn()
    const onViewAllTaskLogs = vi.fn()

    const { rerender } = render(
      <TooltipProvider>
        <ConsoleServicesProvider value={{ auth: createAuth(), dataSource }}>
          <AdminOperationDrawer
            open={true}
            onOpenChange={onOpenChange}
            operations={[opA, opB]}
            selectedOperationId={opA.operationId}
            onSelectOperation={onSelectOperation}
            onOperationUpdated={onOperationUpdated}
            onViewAllTaskLogs={onViewAllTaskLogs}
          />
        </ConsoleServicesProvider>
      </TooltipProvider>,
    )

    const drawer = await screen.findByRole('dialog', {
      name: '批量作业进度',
    })

    // 1. 8 项守恒计数校验（总计 = 9000 + 50 + 900 + 30 + 15 + 3 + 2 = 10000）
    const countsRegion = within(drawer).getByLabelText('批次分项守恒计数')
    expect(
      countsRegion.querySelector('[data-count-key="total"]')?.textContent,
    ).toBe('总计10000')
    expect(
      countsRegion.querySelector('[data-count-key="queued"]')?.textContent,
    ).toBe('排队9000')
    expect(
      countsRegion.querySelector('[data-count-key="running"]')?.textContent,
    ).toBe('执行中50')
    expect(
      countsRegion.querySelector('[data-count-key="succeeded"]')?.textContent,
    ).toBe('成功900')
    expect(
      countsRegion.querySelector('[data-count-key="skipped"]')?.textContent,
    ).toBe('跳过30')
    expect(
      countsRegion.querySelector('[data-count-key="failed"]')?.textContent,
    ).toBe('失败15')
    expect(
      countsRegion.querySelector('[data-count-key="cancelled"]')?.textContent,
    ).toBe('已停止3')
    expect(
      countsRegion.querySelector('[data-count-key="unknown"]')?.textContent,
    ).toBe('未确认2')

    // 2. 有界分页仅渲染 50 行，不把一万条直接塞进 DOM
    await waitFor(() => {
      expect(listAdminOperationItems).toHaveBeenCalledWith(
        'op-10k-probe',
        { page: 1, pageSize: 50, onlyAbnormal: false },
        expect.any(AbortSignal),
      )
    })
    expect(within(drawer).getAllByRole('row')).toHaveLength(51) // 1 thead + 50 tbody rows

    // 3. C03 开放 /task-logs 后，J05「查看全部任务日志」自动开放且携带当前 operationId 跳转
    const viewAllBtn = within(drawer).getByRole('button', {
      name: '查看全部任务日志',
    })
    await user.click(viewAllBtn)
    expect(onViewAllTaskLogs).toHaveBeenCalledWith('op-10k-probe')

    // 4. 开启「仅看异常」-> 携带 onlyAbnormal=true 拉取异常分项
    await user.click(within(drawer).getByRole('switch', { name: '仅看异常' }))
    await waitFor(() => {
      expect(listAdminOperationItems).toHaveBeenLastCalledWith(
        'op-10k-probe',
        { page: 1, pageSize: 50, onlyAbnormal: true },
        expect.any(AbortSignal),
      )
    })
    expect(
      await within(drawer).findByText('fail15@example.test'),
    ).toBeInTheDocument()
    expect(within(drawer).getByText('强制代理不可达')).toBeInTheDocument()

    // 5. 关闭/收起抽屉绝不调用 cancelAdminOperation
    await user.click(within(drawer).getByRole('button', { name: '收起抽屉' }))
    expect(onOpenChange).toHaveBeenCalledWith(false)
    expect(cancelAdminOperation).not.toHaveBeenCalled()

    // 6. 显式点击「停止任务」并二次确认 -> 仅停止 op-10k-probe
    await user.click(within(drawer).getByRole('button', { name: '停止任务' }))
    const stopDialog = screen.getAllByRole('dialog').at(-1)!
    await user.click(
      within(stopDialog).getByRole('button', { name: '确认停止任务' }),
    )
    await waitFor(() => {
      expect(cancelAdminOperation).toHaveBeenCalledWith('op-10k-probe')
    })
    expect(onOperationUpdated).toHaveBeenCalledWith(
      expect.objectContaining({
        operationId: 'op-10k-probe',
        status: 'cancel_requested',
      }),
    )

    // 7. 切换到已终态批次 opB -> 不再显示「停止任务」按钮
    rerender(
      <TooltipProvider>
        <ConsoleServicesProvider value={{ auth: createAuth(), dataSource }}>
          <AdminOperationDrawer
            open={true}
            onOpenChange={onOpenChange}
            operations={[opA, opB]}
            selectedOperationId={opB.operationId}
            onSelectOperation={onSelectOperation}
            onOperationUpdated={onOperationUpdated}
          />
        </ConsoleServicesProvider>
      </TooltipProvider>,
    )
    await waitFor(() => {
      expect(listAdminOperationItems).toHaveBeenCalledWith(
        'op-done-refresh',
        { page: 1, pageSize: 50, onlyAbnormal: false },
        expect.any(AbortSignal),
      )
    })
    expect(
      within(screen.getByRole('dialog', { name: '批量作业进度' })).queryByRole(
        'button',
        { name: '停止任务' },
      ),
    ).not.toBeInTheDocument()
  })

  it('C4 / W7 / NIT-1 / NIT-2：activeRevision 递增不中止慢查询且后台刷新不禁用跳页输入；支持 pollError 警示重试、group/aria-pressed 与终态自动关取消弹窗', async () => {
    const user = userEvent.setup()

    type DeferredItems = {
      promise: Promise<AdminOperationItemsResult>
      resolve: (val: AdminOperationItemsResult) => void
      signal?: AbortSignal
    }
    const calls: DeferredItems[] = []

    const makeItemsResult = (
      opId: string,
      page: number,
      revision: number,
    ): AdminOperationItemsResult => ({
      operationId: opId,
      revision,
      counts: makeHeader({ operationId: opId, revision }).counts,
      items: Array.from({ length: 50 }, (_, idx) => ({
        seqId: idx + 1,
        operationId: opId,
        targetIndex: (page - 1) * 50 + idx,
        targetType: 'account',
        targetId: `acc-p${page}-${idx + 1}`,
        targetLabel: `p${page}-user${idx + 1}@example.test`,
        status: 'succeeded' as const,
        attemptCount: 1,
        updatedAtMs: 1735600010000 + revision,
      })),
      total: 10000,
      page,
      pageSize: 50,
    })

    const listAdminOperationItems = vi.fn(
      (
        _opId: string,
        _query?: { onlyAbnormal?: boolean; page?: number; pageSize?: number },
        signal?: AbortSignal,
      ) => {
        let resolve!: (val: AdminOperationItemsResult) => void
        const promise = new Promise<AdminOperationItemsResult>((res) => {
          resolve = res
        })
        calls.push({ promise, resolve, signal })
        return promise
      },
    )

    const onRefreshOperations = vi.fn()
    const opA = makeHeader({
      operationId: 'op-10k-slow',
      action: 'probe',
      status: 'running',
      revision: 12,
    })
    const opB = makeHeader({
      operationId: 'op-other',
      action: 'refresh',
      status: 'running',
      revision: 4,
    })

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
      listAdminOperationItems,
      cancelAdminOperation: vi.fn(async () => ({ operation: opA })),
    }

    const renderDrawer = (headerA: AdminOperationHeader, pollErr: string | null) => (
      <TooltipProvider>
        <ConsoleServicesProvider value={{ auth: createAuth(), dataSource }}>
          <AdminOperationDrawer
            open={true}
            onOpenChange={vi.fn()}
            operations={[headerA, opB]}
            selectedOperationId={headerA.operationId}
            onSelectOperation={vi.fn()}
            onRefreshOperations={onRefreshOperations}
            pollError={pollErr}
          />
        </ConsoleServicesProvider>
      </TooltipProvider>
    )

    const { rerender } = render(renderDrawer(opA, '轮询网关超时 (504)'))

    const drawer = await screen.findByRole('dialog', { name: '批量作业进度' })

    // W7：顶部清晰展示 pollError + 重试按钮
    const alertBar = within(drawer).getByRole('alert')
    expect(alertBar).toHaveTextContent('轮询网关超时 (504)')
    await user.click(within(alertBar).getByRole('button', { name: '重试' }))
    expect(onRefreshOperations).toHaveBeenCalledTimes(1)

    // NIT-2：多批次切换条采用 role="group" + aria-pressed，不使用缺 tabpanel 的 role="tablist"
    const switcher = within(drawer).getByRole('group', { name: '切换并发批次' })
    expect(within(drawer).queryByRole('tablist')).not.toBeInTheDocument()
    const switchButtons = within(switcher).getAllByRole('button')
    expect(switchButtons).toHaveLength(2)
    expect(switchButtons[0]).toHaveAttribute('aria-pressed', 'true')
    expect(switchButtons[1]).toHaveAttribute('aria-pressed', 'false')

    // C4-1：慢查询仍在途时，activeRevision 从 12 -> 13 -> 14 递增，绝不 abort 第 1 次在途请求
    expect(calls).toHaveLength(1)
    expect(calls[0]!.signal?.aborted).toBe(false)

    rerender(renderDrawer({ ...opA, revision: 13 }, null))
    rerender(renderDrawer({ ...opA, revision: 14 }, null))
    expect(calls[0]!.signal?.aborted).toBe(false)
    expect(calls).toHaveLength(1)

    // 解决第 1 次慢查询 -> 首屏落定后自动节流补采最新 revision（第 2 次请求）
    calls[0]!.resolve(makeItemsResult(opA.operationId, 1, 12))
    expect(
      await within(drawer).findByText('p1-user1@example.test'),
    ).toBeInTheDocument()

    await waitFor(() => {
      expect(calls).toHaveLength(2)
    })

    // C4-2：后台 revision 补采（第 2 次请求在途）绝不禁用分页条或打断跳页输入框 jumpDraft
    const jumpInput = within(drawer).getByRole('textbox', { name: '跳转页码' })
    expect(jumpInput).not.toBeDisabled()
    await user.type(jumpInput, '120')
    expect(jumpInput).toHaveValue('120')

    // 此时即便 revision 再次跳变，后台刷新仍不禁用 jumpInput、不清空 jumpDraft、不 abort 第 2 次请求
    rerender(renderDrawer({ ...opA, revision: 15 }, null))
    expect(calls[1]!.signal?.aborted).toBe(false)
    expect(jumpInput).not.toBeDisabled()
    expect(jumpInput).toHaveValue('120')

    // 按 Enter 跳至第 120 页 -> queryScopeKey 真正变更，立即 abort 第 2 次旧页请求并发起第 120 页请求
    await user.keyboard('{Enter}')
    await waitFor(() => {
      expect(calls[1]!.signal?.aborted).toBe(true)
      expect(calls).toHaveLength(3)
    })
    expect(listAdminOperationItems).toHaveBeenLastCalledWith(
      'op-10k-slow',
      { page: 120, pageSize: 50, onlyAbnormal: false },
      expect.any(AbortSignal),
    )
    calls[2]!.resolve(makeItemsResult(opA.operationId, 120, 15))
    expect(
      await within(drawer).findByText('p120-user1@example.test'),
    ).toBeInTheDocument()

    // NIT-1：打开停止任务确认框后，若批次此时进入终态（succeeded），确认框自动关闭
    await user.click(within(drawer).getByRole('button', { name: '停止任务' }))
    expect(
      screen.getByRole('dialog', { name: '确认停止当前批次任务' }),
    ).toBeInTheDocument()

    rerender(
      renderDrawer(
        { ...opA, status: 'succeeded', canCancel: false, revision: 16 },
        null,
      ),
    )
    await waitFor(() => {
      expect(
        screen.queryByRole('dialog', { name: '确认停止当前批次任务' }),
      ).not.toBeInTheDocument()
    })
  })

  it('C03 单次同步操作、未认证安全事件与 uncertain 待核对状态：不渲染空批次表格，清晰展示脱敏 diff、已删除快照与告警提示', async () => {
    const user = userEvent.setup()
    const listAdminOperationItems = vi.fn()
    const getAdminOperationDetail = vi.fn(async (opId: string) => ({
      operation:
        opId === 'op-sync-key-1'
          ? syncOp
          : opId === 'op-sec-login-fail'
            ? secOp
            : uncertainOp,
      events: [
        {
          seqId: 1,
          operationId: opId,
          eventType: 'committed',
          level: 'info',
          message: '同步审计记录已落盘',
          createdAtMs: 1735600001500,
        },
      ],
    }))

    const syncOp = makeHeader({
      operationId: 'op-sync-key-1',
      kind: 'sync',
      module: 'keys',
      action: 'delete',
      scopeKind: 'single',
      targetType: 'api_key',
      targetId: 'key-prod-99',
      targetLabel: '已删除旧密钥',
      sourceIp: '198.51.100.7',
      status: 'succeeded',
      canCancel: false,
      summary: '删除应用 API 密钥并保留历史快照',
      counts: {
        total: 1,
        queued: 0,
        running: 0,
        succeeded: 1,
        skipped: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
      diff: {
        name: { before: '旧名称', after: '新名称' },
        api_key: { changed: true },
        password: { changed: true },
      },
      scope: {
        mode: 'sync',
        reason: '轮换下线',
      },
      createdAtMs: 1735600000000,
      finishedAtMs: 1735600000420,
    })

    const secOp = makeHeader({
      operationId: 'op-sec-login-fail',
      kind: 'security_event',
      module: 'auth',
      action: 'login_failed',
      actorType: 'unauthenticated_security',
      actorId: 'anonymous',
      sourceIp: '203.0.113.88',
      targetType: 'admin_session',
      targetId: 'login',
      targetLabel: '管理员登录入口',
      status: 'rejected',
      reasonCode: 'invalid_password',
      canCancel: false,
      summary: '管理员登录密码校验失败',
      counts: {
        total: 1,
        queued: 0,
        running: 0,
        succeeded: 0,
        skipped: 0,
        failed: 1,
        cancelled: 0,
        unknown: 0,
      },
    })

    const uncertainOp = makeHeader({
      operationId: 'op-uncertain-1',
      kind: 'sync',
      module: 'backups',
      action: 'restore',
      status: 'uncertain',
      reasonCode: 'audit_persist_uncertain',
      canCancel: false,
      summary: '逻辑恢复提交后状态待核对',
    })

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
      listAdminOperationItems,
      getAdminOperationDetail,
    }

    const { rerender } = render(
      <TooltipProvider>
        <ConsoleServicesProvider value={{ auth: createAuth(), dataSource }}>
          <AdminOperationDrawer
            open={true}
            mode="single"
            onOpenChange={vi.fn()}
            operations={[syncOp]}
            selectedOperationId={syncOp.operationId}
            onSelectOperation={vi.fn()}
          />
        </ConsoleServicesProvider>
      </TooltipProvider>,
    )

    const dialog = await screen.findByRole('dialog', { name: '操作审计详情' })
    // 绝不拉取批次分项，不渲染空批次表格
    expect(listAdminOperationItems).not.toHaveBeenCalled()
    expect(within(dialog).queryByText('逐项明细')).not.toBeInTheDocument()
    expect(within(dialog).getByText('API 密钥')).toBeInTheDocument()
    expect(within(dialog).getByText('删除密钥')).toBeInTheDocument()
    expect(within(dialog).getByText('198.51.100.7')).toBeInTheDocument()
    expect(
      within(dialog).getByText('目标已删除（历史快照）'),
    ).toBeInTheDocument()
    expect(within(dialog).getByText('旧名称')).toBeInTheDocument()
    expect(within(dialog).getByText('新名称')).toBeInTheDocument()
    expect(within(dialog).getAllByText('已更改（脱敏保护）')).toHaveLength(2)
    expect(within(dialog).getByText('轮换下线')).toBeInTheDocument()

    // 展开阶段事件
    await user.click(
      within(dialog).getByRole('button', { name: /阶段事件与状态轨迹/ }),
    )
    expect(
      await within(dialog).findByText('同步审计记录已落盘'),
    ).toBeInTheDocument()

    // 切换至未认证安全事件
    rerender(
      <TooltipProvider>
        <ConsoleServicesProvider value={{ auth: createAuth(), dataSource }}>
          <AdminOperationDrawer
            open={true}
            mode="single"
            onOpenChange={vi.fn()}
            operations={[secOp]}
            selectedOperationId={secOp.operationId}
            onSelectOperation={vi.fn()}
          />
        </ConsoleServicesProvider>
      </TooltipProvider>,
    )
    const secDialog = await screen.findByRole('dialog', {
      name: '安全事件详情',
    })
    expect(within(secDialog).getByText('未认证安全事件')).toBeInTheDocument()
    expect(within(secDialog).getByText('登录认证失败')).toBeInTheDocument()
    expect(within(secDialog).getByText('203.0.113.88')).toBeInTheDocument()
    expect(within(secDialog).getByText('管理员密码错误')).toBeInTheDocument()

    // 切换至 uncertain 待核对状态
    rerender(
      <TooltipProvider>
        <ConsoleServicesProvider value={{ auth: createAuth(), dataSource }}>
          <AdminOperationDrawer
            open={true}
            mode="single"
            onOpenChange={vi.fn()}
            operations={[uncertainOp]}
            selectedOperationId={uncertainOp.operationId}
            onSelectOperation={vi.fn()}
          />
        </ConsoleServicesProvider>
      </TooltipProvider>,
    )
    const uncertainDialog = await screen.findByRole('dialog', {
      name: '操作审计详情',
    })
    expect(within(uncertainDialog).getByRole('alert')).toHaveTextContent(
      '操作可能已生效但状态待核对，请核查目标现状后再决定，切勿盲目重试。',
    )
  })

  it('C1 / W4 / W5 / W7 / NIT-1：严格脱敏标记判定、批次 interrupted 警示与冻结 scope（含展开）、eventsState 按 sessionEpoch 隔离、长 targetId 防溢出与纯化 clockTickMs', async () => {
    const user = userEvent.setup()

    // 1. W4 + NIT-3：batch_job 分支渲染 interrupted 警示横幅、reasonCode 中文说明与超过 4 项可展开冻结 scope
    const interruptedBatch = makeHeader({
      operationId: 'op-batch-interrupted-1',
      kind: 'batch_job',
      module: 'accounts',
      action: 'probe',
      status: 'interrupted',
      reasonCode: 'service_restarted',
      canCancel: false,
      summary: '重启前已处理 3/10 个账号',
      scope: {
        channel: 'chatgpt',
        status_mode: 'effective',
        keyword: 'vip-team',
        window_seconds: 60,
        suppressed_count: 4,
      },
      counts: {
        total: 10,
        queued: 7,
        running: 0,
        succeeded: 3,
        skipped: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
    })

    // 2. C1 + W7 + NIT-1：同步操作混合字段 { changed: true, extra: 'visible' } 绝不误判为「已更改（脱敏保护）」，长 targetId 含 min-w-0 break-all，使用外部 clockTickMs
    const longTargetId =
      'opaque_target_identifier_without_spaces_0123456789abcdef0123456789abcdef'
    const activeSyncOp = makeHeader({
      operationId: 'op-sync-active-c1',
      kind: 'sync',
      module: 'settings',
      action: 'update',
      targetType: 'settings',
      targetId: longTargetId,
      targetLabel: '系统配置',
      status: 'running',
      canCancel: false,
      createdAtMs: 1_735_600_000_000,
      startedAtMs: 1_735_600_000_000,
      updatedAtMs: 1_735_600_001_000,
      finishedAtMs: undefined,
      diff: {
        password: { changed: true },
        mixed_meta: { changed: true, extra: 'keep-visible' },
      },
    })

    const makeSession = (epoch: number): AuthSession => ({
      phase: 'authenticated',
      authenticated: true,
      sessionEpoch: epoch,
      displayName: '管理员',
      version: '1.0.0',
      setup: { state: 'installed', database: null },
      bootError: null,
      uncertainReason: null,
      sessionNotice: null,
    })

    let currentEpoch = 1
    let currentSession = makeSession(1)
    const listeners = new Set<() => void>()
    const auth: ConsoleAuthService = {
      getSession: () => currentSession,
      subscribe: (fn) => {
        listeners.add(fn)
        return () => listeners.delete(fn)
      },
      initialize: async () => currentSession,
      recheckSetup: async () => currentSession,
      recheckSession: async () => currentSession,
      login: async () => currentSession,
      logout: async () => ({ status: 'logged_out' }),
    }

    let detailResolveEpoch2!: (val: {
      operation: AdminOperationHeader
      events: Array<{
        seqId: number
        operationId: string
        eventType: string
        level: string
        message: string
        createdAtMs: number
      }>
    }) => void

    const getAdminOperationDetail = vi.fn(async (opId: string) => {
      if (currentEpoch === 1) {
        return {
          operation: activeSyncOp,
          events: [
            {
              seqId: 1,
              operationId: opId,
              eventType: 'started',
              level: 'info',
              message: '旧会话阶段事件_EPOCH_1',
              createdAtMs: 1_735_600_001_000,
            },
          ],
        }
      }
      return new Promise<{
        operation: AdminOperationHeader
        events: Array<{
          seqId: number
          operationId: string
          eventType: string
          level: string
          message: string
          createdAtMs: number
        }>
      }>((resolve) => {
        detailResolveEpoch2 = resolve
      })
    })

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
      listAdminOperationItems: vi.fn(async (opId: string) => ({
        operationId: opId,
        revision: 12,
        counts: interruptedBatch.counts,
        items: [],
        total: 0,
        page: 1,
        pageSize: 50,
      })),
      getAdminOperationDetail,
    }

    const { rerender } = render(
      <TooltipProvider>
        <ConsoleServicesProvider value={{ auth, dataSource }}>
          <AdminOperationDrawer
            open={true}
            mode="batch"
            onOpenChange={vi.fn()}
            operations={[interruptedBatch]}
            selectedOperationId={interruptedBatch.operationId}
            onSelectOperation={vi.fn()}
          />
        </ConsoleServicesProvider>
      </TooltipProvider>,
    )

    const batchDialog = await screen.findByRole('dialog', {
      name: '批量作业进度',
    })
    // W4：interrupted 警示横幅 + reasonCode 中文说明 + 冻结筛选条件（默认展示前 4 项，点击展开第 5 项）
    expect(within(batchDialog).getByRole('alert')).toHaveTextContent(
      '服务重启或维护导致批次中断',
    )
    expect(within(batchDialog).getByText('service_restarted')).toBeInTheDocument()
    expect(within(batchDialog).getByText('状态口径：')).toBeInTheDocument()
    expect(within(batchDialog).getByText('检索关键词：')).toBeInTheDocument()
    expect(within(batchDialog).getByText('限流窗口秒数：')).toBeInTheDocument()
    expect(
      within(batchDialog).queryByText('已折叠次数：'),
    ).not.toBeInTheDocument()

    await user.click(
      within(batchDialog).getByRole('button', { name: '展开全部（5）' }),
    )
    expect(within(batchDialog).getByText('已折叠次数：')).toBeInTheDocument()

    // 切换至同步操作检查 C1、W7、NIT-1 与 W5
    rerender(
      <TooltipProvider>
        <ConsoleServicesProvider value={{ auth, dataSource }}>
          <AdminOperationDrawer
            open={true}
            mode="single"
            onOpenChange={vi.fn()}
            operations={[activeSyncOp]}
            selectedOperationId={activeSyncOp.operationId}
            onSelectOperation={vi.fn()}
            clockTickMs={1_735_600_045_000}
          />
        </ConsoleServicesProvider>
      </TooltipProvider>,
    )

    const singleDialog = await screen.findByRole('dialog', {
      name: '操作审计详情',
    })
    // C1：仅有 password 为严格标记，mixed_meta 绝不误渲染为「已更改（脱敏保护）」
    expect(within(singleDialog).getAllByText('已更改（脱敏保护）')).toHaveLength(
      1,
    )
    expect(within(singleDialog).getByText(/keep-visible/)).toBeInTheDocument()

    // W7：长 targetId 含 min-w-0 break-all
    const targetCode = within(singleDialog).getByText(longTargetId)
    expect(targetCode.className).toContain('min-w-0')
    expect(targetCode.className).toContain('break-all')

    // NIT-1：耗时严格按传入 clockTickMs（45s）计算
    expect(within(singleDialog).getByText('进行中 · 45 秒')).toBeInTheDocument()

    // W5：展开阶段事件看到 epoch=1 事件，切到 epoch=2 且新请求在途时绝不泄漏旧会话事件
    await user.click(
      within(singleDialog).getByRole('button', { name: /阶段事件与状态轨迹/ }),
    )
    expect(
      await within(singleDialog).findByText('旧会话阶段事件_EPOCH_1'),
    ).toBeInTheDocument()

    currentEpoch = 2
    currentSession = makeSession(2)
    for (const fn of listeners) fn()

    await waitFor(() => {
      expect(
        within(singleDialog).queryByText('旧会话阶段事件_EPOCH_1'),
      ).not.toBeInTheDocument()
    })

    detailResolveEpoch2({
      operation: activeSyncOp,
      events: [
        {
          seqId: 2,
          operationId: activeSyncOp.operationId,
          eventType: 'started',
          level: 'info',
          message: '新会话阶段事件_EPOCH_2',
          createdAtMs: 1_735_600_002_000,
        },
      ],
    })
    expect(
      await within(singleDialog).findByText('新会话阶段事件_EPOCH_2'),
    ).toBeInTheDocument()
  })
})

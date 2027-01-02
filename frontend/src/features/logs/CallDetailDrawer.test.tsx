import * as React from 'react'
import {
  act,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { TooltipProvider } from '@/components/ui/tooltip'
import {
  ConsoleServiceError,
  type AuthSession,
  type CallRecordDetail,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type ImageTaskDetailResponse,
} from '@/contracts/console'
import {
  ConsoleServicesProvider,
  type ConsoleServices,
} from '@/contracts/context'
import {
  CALL_J03_RECHECK_INTERVAL_MS,
  CallDetailDrawer,
  type CallDrawerTarget,
} from './CallDetailDrawer'

function makeBaseCallDetail(
  overrides?: Partial<CallRecordDetail>,
): CallRecordDetail {
  return {
    call: {
      seqId: 101,
      callId: 'call_2026_001',
      instanceGeneration: 1,
      requestId: 'req_ext_001',
      traceId: 'trace_ext_001',
      endpoint: '/v1/images/generations',
      method: 'POST',
      operation: 'generate',
      callerKind: 'api_key',
      apiKeyId: 'key_prod_01',
      apiKeyName: '生产画图网关',
      channelId: 'chatgpt',
      lineId: 'web',
      model: 'gpt-image-2.6',
      accountId: 'acct_opaque_01',
      accountLabel: 'acct_opaque_01',
      taskId: 'task_img_001',
      idempotencyOutcome: 'created',
      httpStatus: 504,
      finalStatus: 'succeeded',
      taskFinalStatus: 'succeeded',
      errorCode: '',
      errorStage: '',
      summary: '网关超时后后台异步恢复成功',
      startedAtMs: Date.parse('2026-04-01T08:00:00Z'),
      endedAtMs: Date.parse('2026-04-01T08:00:12Z'),
      durationMs: 12000,
      requestedCount: 2,
      succeededCount: 2,
      outboundAttempts: 1,
      hasImages: true,
      stagesTruncated: false,
      snapshotTruncated: false,
    },
    request: {
      headers: {
        'content-type': 'application/json',
        accept: 'application/json',
      },
      clientCategory: 'openai-python',
      idempotencyKeyPresent: true,
      params: {
        model: 'gpt-image-2.6',
        operation: 'generate',
        size: '1024x1024',
        quality: 'high',
        responseFormat: 'url',
        n: 2,
      },
    },
    response: {
      httpStatus: 504,
      headers: {
        'content-type': 'application/json',
      },
      errorCode: 'upstream_timeout',
      errorType: 'timeout',
      errorMessage: '上游响应超时，已转入异步恢复',
    },
    trace: {
      spans: [
        {
          stage: 'ingress',
          status: 'ok',
          startOffsetMs: 0,
          endOffsetMs: 12,
          durationMs: 12,
          incomplete: false,
          inProgress: false,
        },
        {
          stage: 'account_select',
          status: 'ok',
          startOffsetMs: 12,
          endOffsetMs: 45,
          durationMs: 33,
          incomplete: false,
          inProgress: false,
        },
        {
          stage: 'upstream_execute',
          status: 'ok',
          startOffsetMs: 45,
          endOffsetMs: 11800,
          durationMs: 11755,
          incomplete: false,
          inProgress: false,
        },
      ],
      subEvents: [
        {
          parentStage: 'upstream_execute',
          subStage: 'pow',
          status: 'ok',
          count: 1,
          startOffsetMs: 50,
          endOffsetMs: 280,
          durationMs: 230,
          firstDurationMs: 230,
          lastDurationMs: 230,
        },
        {
          parentStage: 'upstream_execute',
          subStage: 'poll',
          status: 'ok',
          count: 6,
          startOffsetMs: 400,
          endOffsetMs: 10500,
          durationMs: 10100,
          firstDurationMs: 900,
          lastDurationMs: 1450,
        },
      ],
      stagesTruncated: false,
    },
    meta: {
      proxySource: 'proxy-group-us',
      source: 'call_record',
      snapshotTruncated: false,
      stagesTruncated: false,
    },
    taskCorrelationStatus: 'linked',
    relatedCallIds: ['call_2026_001', 'call_2026_002'],
    task: {
      taskId: 'task_img_001',
      status: 'succeeded',
      channelId: 'chatgpt',
      lineId: 'web',
      operation: 'generate',
      model: 'gpt-image-2.6',
      executionDurationMs: 18500,
      requestedCount: 2,
      succeededCount: 2,
      recoverySource: 'background_poll',
      settlementStatus: 'settled',
      pendingVerification: false,
      images: [
        {
          rel: '2026-04-01/img-a.png',
          url: '/images/2026-04-01/img-a.png',
          thumbnailUrl: '/image-thumbnails/2026-04-01/img-a.png',
          width: 1024,
          height: 1024,
          sizeBytes: 245760,
          mimeType: 'image/png',
          replicaStatus: 'synced',
        },
        {
          rel: '2026-04-01/img-b.png',
          url: '/images/2026-04-01/img-b.png',
          thumbnailUrl: '/image-thumbnails/2026-04-01/img-b.png',
          width: 1024,
          height: 1024,
          sizeBytes: 262144,
          mimeType: 'image/png',
          replicaStatus: 'synced',
        },
      ],
      recoveryEvents: [
        {
          ts: '2026-04-01T08:00:18Z',
          source: 'background_poll',
          outcome: 'succeeded',
          detail: '后台轮询拉取产物成功',
        },
      ],
    },
    ...overrides,
  }
}

function makeLegacyTaskDetail(
  overrides?: Partial<ImageTaskDetailResponse>,
): ImageTaskDetailResponse {
  return {
    item: {
      taskId: 'task_legacy_777',
      channelId: 'vivify',
      lineId: 'vivify',
      model: 'vivify-v1',
      operation: 'generate',
      callerKind: 'api_key',
      callerLabel: '历史网关',
      accountAlias: 'acct_old_01',
      status: 'pending_verification',
      requestedCount: 1,
      succeededCount: 0,
      elapsedMs: 9200,
      createdAt: 1775000000,
      updatedAt: 1775000009,
      generationState: 'pending_verification',
      settlementState: 'not_succeeded',
      recoveryState: 'awaiting_manual_verification',
      errorCode: 'upstream_disconnect',
      errorHttpStatus: 502,
      recoveryReasonCode: 'upstream_disconnect',
      storageSummary: {
        total: 0,
        localAvailable: 0,
        stagingAvailable: 0,
        webdavAvailable: 0,
        pendingSync: 0,
        syncFailed: 0,
        expired: 0,
        unavailable: 0,
      },
    },
    artifacts: [],
    settlement: {
      state: 'not_succeeded',
      taskUsageRecorded: false,
      dedupUsageSettled: false,
      usageEntryPresent: false,
      usageEntryAggregatedOrPruned: false,
      settledCount: 0,
    },
    recovery: {
      state: 'awaiting_manual_verification',
      reasonCode: 'upstream_disconnect',
      canAutoRecover: false,
      externalAttempts: 1,
      maxExternalAttempts: 3,
      localAttempts: 1,
      nextAttemptAt: 0,
      deadlineAt: 0,
      source: 'image_task',
    },
    relatedLogs: {
      items: [],
      truncated: false,
    },
    asOf: '2026-04-01T08:01:00Z',
    ...overrides,
  }
}

function createServices(
  overrides?: Partial<ConsoleDataSource>,
): ConsoleServices {
  const session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: 1,
    displayName: '管理员',
    version: __APP_VERSION__,
    setup: { state: 'installed', database: null },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
  }
  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: () => () => {},
    initialize: vi.fn().mockResolvedValue(session),
    recheckSetup: vi.fn().mockResolvedValue(session),
    recheckSession: vi.fn().mockResolvedValue(session),
    login: vi.fn().mockResolvedValue(session),
    logout: vi.fn().mockResolvedValue({ status: 'logged_out' as const }),
  }
  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    fetchPrivateMediaBlob: vi.fn().mockResolvedValue({
      objectUrl: 'blob:mock-private-image',
      mimeType: 'image/png',
      size: 128,
      revoke: vi.fn(),
    }),
    ...overrides,
  }
  return { auth, dataSource }
}

function renderDrawer(
  target: CallDrawerTarget | null,
  services: ConsoleServices,
  props?: Partial<React.ComponentProps<typeof CallDetailDrawer>>,
) {
  const onClose = props?.onClose ?? vi.fn()
  const onOpenInGallery = props?.onOpenInGallery ?? vi.fn()
  const onOpenInPendingVerification =
    props?.onOpenInPendingVerification ?? vi.fn()
  const onSelectCallId = props?.onSelectCallId ?? vi.fn()

  const view = render(
    <ConsoleServicesProvider value={services}>
      <TooltipProvider delayDuration={0}>
        <CallDetailDrawer
          target={target}
          isMobile={false}
          orderedCallIds={['call_2026_001', 'call_2026_002']}
          onSelectCallId={onSelectCallId}
          onClose={onClose}
          onOpenInGallery={onOpenInGallery}
          onOpenInPendingVerification={onOpenInPendingVerification}
          {...props}
        />
      </TooltipProvider>
    </ConsoleServicesProvider>,
  )

  return {
    ...view,
    onClose,
    onOpenInGallery,
    onOpenInPendingVerification,
    onSelectCallId,
  }
}

describe('C04 CallDetailDrawer（统一 4 分区单抽屉）', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('完整渲染 4 分区：分列首次 HTTP 回包与最终执行结果、未经过阶段不补零、渐进展开上游子事件、多图与共享关联调用及逐层 Esc', async () => {
    const user = userEvent.setup()
    const detail = makeBaseCallDetail()
    const getCallDetail = vi.fn().mockResolvedValue(detail)
    const services = createServices({ getCallDetail })

    const { onClose, onOpenInGallery, onSelectCallId } = renderDrawer(
      { kind: 'call', callId: 'call_2026_001' },
      services,
    )

    const drawer = await screen.findByTestId('call-detail-drawer')
    expect(getCallDetail).toHaveBeenCalledWith(
      'call_2026_001',
      expect.any(AbortSignal),
    )

    // 分区 1：请求概览明确分列 HTTP 504 (12.0 s) 与 最终成功 (18.5 s)，不改写原 HTTP
    const overview = within(drawer).getByTestId('call-detail-section-overview')
    expect(overview).toHaveTextContent('首次 HTTP 回包与请求耗时')
    expect(overview).toHaveTextContent('HTTP 504')
    expect(overview).toHaveTextContent('12.0 s')
    expect(overview).toHaveTextContent('图片最终执行状态与执行耗时')
    expect(overview).toHaveTextContent('成功')
    expect(overview).toHaveTextContent('18.5 s')
    expect(overview).toHaveTextContent('生产画图网关')

    // 分区 2：链路追踪仅展示实采 3 个阶段（未经过的 proxy_resolve / result_save 不补零）
    const traceSection = within(drawer).getByTestId('call-detail-section-trace')
    expect(
      within(traceSection).getByTestId('call-trace-span-ingress'),
    ).toBeInTheDocument()
    expect(
      within(traceSection).getByTestId('call-trace-span-upstream_execute'),
    ).toBeInTheDocument()
    expect(
      within(traceSection).queryByTestId('call-trace-span-proxy_resolve'),
    ).not.toBeInTheDocument()
    expect(
      within(traceSection).queryByTestId('call-trace-span-result_save'),
    ).not.toBeInTheDocument()

    // 渐进展开上游子事件：合并轮询次数与首末耗时可见，且声明不重复累加总耗时
    await user.click(
      within(traceSection).getByRole('button', { name: /展开上游子事件/ }),
    )
    const pollSub = within(traceSection).getByTestId('call-sub-event-poll')
    expect(pollSub).toHaveTextContent('×6 次（已合并）')
    expect(pollSub).toHaveTextContent('首次 900 ms · 末次 1.45 s')
    expect(traceSection).toHaveTextContent('重叠区间不重复累加进总请求耗时')

    // 分区 3：请求与响应分方向展示白名单头与安全枚举参数
    const httpSection = within(drawer).getByTestId('call-detail-section-http')
    expect(httpSection).toHaveTextContent('openai-python')
    expect(httpSection).toHaveTextContent('已携带（原文不落盘）')
    expect(httpSection).toHaveTextContent('1024x1024')

    // 分区 4：生成结果展示多图、独立计量结算、恢复记录与共享任务 relatedCallIds
    const resultSection = within(drawer).getByTestId(
      'call-detail-section-result',
    )
    expect(resultSection).toHaveTextContent('计量：已结算')
    expect(resultSection).toHaveTextContent('2 / 2 张')
    const relatedBox = within(resultSection).getByTestId(
      'call-detail-related-calls',
    )
    expect(relatedBox).toHaveTextContent('不猜测唯一发起者')
    await user.click(
      within(relatedBox).getByRole('button', { name: 'call_2026_002' }),
    )
    expect(onSelectCallId).toHaveBeenCalledWith('call_2026_002')

    // J11：查看全部产物 / 单图按钮（CallLinkedTaskImage 无权威 imageIndex 时仅传 taskId，绝不用数组下标猜测）
    await user.click(
      within(resultSection).getByRole('button', {
        name: '在图片管理中查看全部产物',
      }),
    )
    expect(onOpenInGallery).toHaveBeenCalledWith('task_img_001')

    await user.click(
      within(resultSection).getByRole('button', { name: '在图库查看第 2 张' }),
    )
    expect(onOpenInGallery).toHaveBeenLastCalledWith('task_img_001')

    // 打开内层原图预览灯箱 -> 内层按钮同样仅传 taskId -> 首次 Esc 仅关灯箱不关外层抽屉 -> 再次 Esc 关外层抽屉
    await user.click(
      within(resultSection).getByRole('button', { name: '预览产物图 #1' }),
    )
    const innerLightbox = await screen.findByTestId(
      'call-detail-image-lightbox',
    )
    expect(
      within(innerLightbox).getByRole('button', {
        name: '在图片管理中查看任务产物',
      }),
    ).toBeInTheDocument()

    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(
        screen.queryByTestId('call-detail-image-lightbox'),
      ).not.toBeInTheDocument()
    })
    expect(onClose).not.toHaveBeenCalled()
    expect(screen.getByTestId('call-detail-drawer')).toBeInTheDocument()

    await user.keyboard('{Escape}')
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('/v1/models 等无媒体请求完整省略第 4 分区（生成结果），并显式展示截断标记', async () => {
    const modelsDetail = makeBaseCallDetail({
      call: {
        ...makeBaseCallDetail().call,
        callId: 'call_models_001',
        endpoint: '/v1/models',
        method: 'GET',
        operation: 'models',
        model: '',
        channelId: '',
        lineId: '',
        taskId: '',
        httpStatus: 200,
        finalStatus: 'succeeded',
        requestedCount: 0,
        succeededCount: 0,
        hasImages: false,
        stagesTruncated: true,
        snapshotTruncated: true,
      },
      trace: {
        spans: [
          {
            stage: 'ingress',
            status: 'ok',
            startOffsetMs: 0,
            endOffsetMs: 5,
            durationMs: 5,
            incomplete: false,
            inProgress: false,
          },
        ],
        subEvents: [],
        stagesTruncated: true,
      },
      meta: {
        source: 'call_record',
        snapshotTruncated: true,
        stagesTruncated: true,
      },
      taskCorrelationStatus: 'none',
      relatedCallIds: [],
      task: null,
    })

    const services = createServices({
      getCallDetail: vi.fn().mockResolvedValue(modelsDetail),
    })
    renderDrawer({ kind: 'call', callId: 'call_models_001' }, services)

    const drawer = await screen.findByTestId('call-detail-drawer')
    expect(
      within(drawer).getByTestId('call-detail-section-overview'),
    ).toBeInTheDocument()
    expect(
      within(drawer).getByTestId('call-detail-section-trace'),
    ).toBeInTheDocument()
    expect(
      within(drawer).getByTestId('call-detail-section-http'),
    ).toBeInTheDocument()
    // 完整省略生成结果分区
    expect(
      within(drawer).queryByTestId('call-detail-section-result'),
    ).not.toBeInTheDocument()
    // 截断标记显式可见
    expect(
      within(drawer).getByTestId('call-detail-stages-truncated'),
    ).toBeInTheDocument()
    expect(
      within(drawer).getByTestId('call-detail-snapshot-truncated'),
    ).toBeInTheDocument()
  })

  it('任务关联冲突（conflict_rejected）显式警示并绝不展示疑似图片结果', async () => {
    const conflictDetail = makeBaseCallDetail({
      taskCorrelationStatus: 'conflict_rejected',
      task: null,
      relatedCallIds: [],
    })
    const services = createServices({
      getCallDetail: vi.fn().mockResolvedValue(conflictDetail),
    })

    renderDrawer({ kind: 'call', callId: 'call_2026_001' }, services)
    const alert = await screen.findByTestId('call-detail-correlation-conflict')
    expect(alert).toHaveTextContent('检测到任务关联冲突，已拒绝展示疑似结果')
    expect(
      screen.queryByRole('button', { name: /预览产物图/ }),
    ).not.toBeInTheDocument()
  })

  it('J03 有界只读重查：异步批写尚未落盘遇 404 时最多只读重查 3 次 × 500ms，落盘后自动呈现', async () => {
    vi.useFakeTimers()
    const detail = makeBaseCallDetail()
    const notFoundErr = new ConsoleServiceError({
      kind: 'validation',
      status: 404,
      code: 'call_not_found',
      message: '未找到调用记录',
      outcomeUnknown: false,
    })
    const getCallDetail = vi
      .fn()
      .mockRejectedValueOnce(notFoundErr)
      .mockRejectedValueOnce(notFoundErr)
      .mockResolvedValueOnce(detail)

    const services = createServices({ getCallDetail })
    renderDrawer(
      { kind: 'call', callId: 'call_2026_001', allowBoundedRecheck: true },
      services,
    )

    // 首次 404 -> 进入第 1 次复查等待
    await act(async () => {
      await Promise.resolve()
    })
    expect(screen.getByTestId('call-detail-rechecking')).toHaveTextContent(
      '第 1/3 次',
    )

    await act(async () => {
      await vi.advanceTimersByTimeAsync(CALL_J03_RECHECK_INTERVAL_MS)
    })
    expect(screen.getByTestId('call-detail-rechecking')).toHaveTextContent(
      '第 2/3 次',
    )

    await act(async () => {
      await vi.advanceTimersByTimeAsync(CALL_J03_RECHECK_INTERVAL_MS)
    })

    expect(getCallDetail).toHaveBeenCalledTimes(3)
    expect(
      screen.getByTestId('call-detail-section-overview'),
    ).toBeInTheDocument()
  })

  it('历史执行账本只读模式：标明无原始 HTTP 入口快照、不伪造时间线，并保留 J12 待核验入口', async () => {
    const user = userEvent.setup()
    const getImageTaskDetail = vi
      .fn()
      .mockResolvedValue(makeLegacyTaskDetail())
    const services = createServices({ getImageTaskDetail })

    const { onOpenInPendingVerification } = renderDrawer(
      { kind: 'legacy_task', taskId: 'task_legacy_777' },
      services,
    )

    const banner = await screen.findByTestId('call-detail-legacy-banner')
    expect(banner).toHaveTextContent('历史执行账本（无原始 HTTP 入口快照）')
    expect(
      screen.getByTestId('call-detail-section-trace'),
    ).toHaveTextContent('历史记录未采集')
    expect(
      screen.getByTestId('call-detail-section-http'),
    ).toHaveTextContent('历史记录未采集')

    await user.click(
      screen.getByRole('button', { name: '前往待核验裁决' }),
    )
    expect(onOpenInPendingVerification).toHaveBeenCalledWith('task_legacy_777')
  })

  it('W2 / W4 / W5 / NIT-5：v1_capture 与 not_settled 标签、冲突拒联禁止第 1 分区 J12、稀疏历史产物传权威 imageIndex、孤立子事件兜底分组', async () => {
    const user = userEvent.setup()

    // 1. W2 + NIT-5：v1_capture / not_settled 与阶段截断后的孤立子事件兜底分组
    const base = makeBaseCallDetail()
    const truncatedOrphanDetail = makeBaseCallDetail({
      meta: {
        ...base.meta,
        source: 'v1_capture',
        stagesTruncated: true,
      },
      trace: {
        spans: [
          {
            stage: 'ingress',
            status: 'ok',
            startOffsetMs: 0,
            endOffsetMs: 10,
            durationMs: 10,
            incomplete: false,
            inProgress: false,
          },
        ],
        subEvents: [
          {
            parentStage: 'upstream_execute',
            subStage: 'poll',
            status: 'ok',
            count: 3,
            startOffsetMs: 200,
            endOffsetMs: 3200,
            durationMs: 3000,
            firstDurationMs: 800,
            lastDurationMs: 1100,
          },
        ],
        stagesTruncated: true,
      },
      task: {
        ...base.task!,
        settlementStatus: 'not_settled',
      },
    })
    const view1 = renderDrawer(
      { kind: 'call', callId: 'call_2026_001' },
      createServices({
        getCallDetail: vi.fn().mockResolvedValue(truncatedOrphanDetail),
      }),
    )

    const drawer1 = await screen.findByTestId('call-detail-drawer')
    expect(
      within(drawer1).getByTestId('call-detail-section-overview'),
    ).toHaveTextContent('实时请求采集')
    expect(
      within(drawer1).getByTestId('call-detail-section-result'),
    ).toHaveTextContent('计量：未结算')

    const orphanBox = within(drawer1).getByTestId(
      'call-trace-orphan-subevents',
    )
    expect(orphanBox).toHaveTextContent('其他上游子事件')
    await user.click(
      within(orphanBox).getByRole('button', { name: /展开其他上游子事件/ }),
    )
    expect(
      within(orphanBox).getByTestId('call-orphan-sub-event-poll'),
    ).toHaveTextContent('×3 次（已合并）')
    view1.unmount()

    // 2. W4：conflict_rejected 且 finalStatus=pending_verification 时，第 1 分区同样禁止显示 J12 跳转按钮
    const conflictPendingDetail = makeBaseCallDetail({
      call: {
        ...base.call,
        finalStatus: 'pending_verification',
        taskId: 'task_conflict_999',
      },
      taskCorrelationStatus: 'conflict_rejected',
      task: null,
      relatedCallIds: [],
    })
    const view2 = renderDrawer(
      { kind: 'call', callId: 'call_2026_001' },
      createServices({
        getCallDetail: vi.fn().mockResolvedValue(conflictPendingDetail),
      }),
    )
    const drawer2 = await screen.findByTestId('call-detail-drawer')
    expect(
      within(drawer2).getByTestId('call-detail-correlation-conflict'),
    ).toBeInTheDocument()
    expect(
      within(drawer2).queryByRole('button', { name: /前往待核验裁决/ }),
    ).not.toBeInTheDocument()
    view2.unmount()

    // 3. W5：历史执行账本携带稀疏权威 imageIndex=2 时，J11 仍精确传递权威 imageIndex=2
    const legacySparse = makeLegacyTaskDetail({
      artifacts: [
        {
          imageIndex: 2,
          rel: '2026-04-01/sparse-idx2.png',
          url: '/images/2026-04-01/sparse-idx2.png',
          thumbnailUrl: '/image-thumbnails/2026-04-01/sparse-idx2.png',
          mimeType: 'image/png',
          size: 4096,
          width: 1024,
          height: 1024,
          storageMode: 'local',
          replicaStatus: 'available',
          readable: true,
          statusCode: 'available',
          local: true,
          webdav: false,
          localAvailable: true,
          webdavAvailable: false,
          stagingAvailable: false,
          expired: false,
          localExpired: false,
          remoteExpired: false,
          remoteExpiresInSeconds: null,
          webdavNodeId: '',
          webdavNodeDisabled: false,
          lastSyncError: '',
        },
      ],
    })
    const { onOpenInGallery } = renderDrawer(
      { kind: 'legacy_task', taskId: 'task_legacy_777' },
      createServices({
        getImageTaskDetail: vi.fn().mockResolvedValue(legacySparse),
      }),
    )
    const legacyBtn = await screen.findByRole('button', {
      name: '在图库查看历史产物第 3 张',
    })
    await user.click(legacyBtn)
    expect(onOpenInGallery).toHaveBeenCalledWith('task_legacy_777', 2)
  })
})

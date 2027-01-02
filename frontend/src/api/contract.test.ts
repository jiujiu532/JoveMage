// @vitest-environment node
import { spawnSync } from 'node:child_process'
import {
  copyFileSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { afterEach, describe, expect, it } from 'vitest'
import {
  looksLikeCredentialString,
  maskDisplayIdentifier,
  parseAccountGroupsResponse,
  parseAccountPoolSummaryResponse,
  parseApiErrorEnvelope,
  parseAuthStatusResponse,
  parseChannelsResponse,
  parseLoginResponse,
  parseLogsOverviewResponse,
  parseModelCatalogResponse,
  parseMonitorRealtimeDetailResponse,
  parseMonitorRealtimeDetailWithMetaResponse,
  parseMonitorRealtimeResponse,
  parseOkResponse,
  parseProxyTestResponse,
  parseSetupStatusResponse,
  parseSetupSubmitResponse,
  projectAccountsListResponse,
} from './schemas'

const __filename = fileURLToPath(import.meta.url)
const __dirname = path.dirname(__filename)
const FRONTEND_DIR = path.resolve(__dirname, '..', '..')
const SPEC_PATH = path.resolve(FRONTEND_DIR, 'openapi', 'admin.json')
const PENDING_PATH = path.resolve(FRONTEND_DIR, 'openapi', 'pending.json')
const SCHEMA_PATH = path.resolve(FRONTEND_DIR, 'src', 'api', 'schema.d.ts')
const CHECK_SCRIPT_PATH = path.resolve(
  FRONTEND_DIR,
  'scripts',
  'check-api-contract.mjs',
)

const tempDirs: string[] = []

function createTempContractCopy(): {
  dir: string
  specPath: string
  pendingPath: string
  schemaPath: string
} {
  const dir = mkdtempSync(path.join(os.tmpdir(), 'jovemage-contract-test-'))
  tempDirs.push(dir)
  const specPath = path.join(dir, 'admin.json')
  const pendingPath = path.join(dir, 'pending.json')
  const schemaPath = path.join(dir, 'schema.d.ts')
  copyFileSync(SPEC_PATH, specPath)
  copyFileSync(PENDING_PATH, pendingPath)
  copyFileSync(SCHEMA_PATH, schemaPath)
  return { dir, specPath, pendingPath, schemaPath }
}

function runCheckCli(args: {
  specPath: string
  pendingPath: string
  schemaPath: string
}) {
  return spawnSync(
    process.execPath,
    [
      CHECK_SCRIPT_PATH,
      '--spec',
      args.specPath,
      '--pending',
      args.pendingPath,
      '--schema',
      args.schemaPath,
    ],
    {
      cwd: FRONTEND_DIR,
      encoding: 'utf8',
    },
  )
}

afterEach(() => {
  while (tempDirs.length > 0) {
    const dir = tempDirs.pop()
    if (dir) {
      rmSync(dir, { recursive: true, force: true })
    }
  }
})

describe('OpenAPI 3.1 contract metadata & HEAD invariants (74 paths / 128 ops — 100% covered)', () => {
  it('declares all 74 canonical paths, 128 covered operations (F1=18, F2=30, F3=23, F4=27, C02=9, C04=5, C05=5, C06=3, C07=8), 40 body-less HEAD operations, and 0 pending operations', () => {
    const spec = JSON.parse(readFileSync(SPEC_PATH, 'utf8')) as {
      openapi: string
      paths: Record<
        string,
        Record<
          string,
          {
            requestBody?: {
              required?: boolean
              content?: Record<string, { schema?: { $ref?: string } }>
            }
            responses?: Record<
              string,
              {
                $ref?: string
                description?: string
                headers?: Record<string, { $ref?: string }>
                content?: Record<string, { schema?: { $ref?: string } }>
              }
            >
          }
        >
      >
      components: {
        responses: Record<string, Record<string, unknown>>
        schemas: Record<string, Record<string, unknown>>
      }
    }
    const pending = JSON.parse(readFileSync(PENDING_PATH, 'utf8')) as {
      schema_version: number
      baseline_admin_paths: number
      baseline_admin_operations: number
      covered_operations_count: number
      pending_operations_count: number
      covered_phases: {
        F1: Array<{ method: string; path: string }>
        F2: Array<{ method: string; path: string }>
        F3: Array<{ method: string; path: string }>
        F4: Array<{ method: string; path: string }>
        C02: Array<{ method: string; path: string }>
        C04: Array<{ method: string; path: string }>
        C05: Array<{ method: string; path: string }>
        C06: Array<{ method: string; path: string }>
        C07: Array<{ method: string; path: string }>
      }
      pending: Array<{ method: string; path: string; phase: string }>
    }

    expect(spec.openapi).toBe('3.1.0')
    expect(Object.keys(spec.paths)).toHaveLength(74)
    expect(pending.schema_version).toBe(1)
    expect(pending.baseline_admin_paths).toBe(74)
    expect(pending.baseline_admin_operations).toBe(128)
    expect(pending.covered_operations_count).toBe(128)
    expect(pending.pending_operations_count).toBe(0)
    expect(pending.covered_phases.F1).toHaveLength(18)
    expect(pending.covered_phases.F2).toHaveLength(30)
    expect(pending.covered_phases.F3).toHaveLength(23)
    expect(pending.covered_phases.F4).toHaveLength(27)
    expect(pending.covered_phases.C02).toHaveLength(9)
    expect(pending.covered_phases.C04).toHaveLength(5)
    expect(pending.covered_phases.C05).toHaveLength(5)
    expect(pending.covered_phases.C06).toHaveLength(3)
    expect(pending.covered_phases.C07).toHaveLength(8)
    expect(pending.pending).toHaveLength(0)

    // 核对 F2 关键扩展字段已写入 OpenAPI Schema
    const poolSummaryProps = spec.components.schemas.AccountPoolSummaryResponse?.properties as Record<string, unknown>
    const chSummaryProps = spec.components.schemas.ChannelAccountSummary?.properties as Record<string, unknown>
    const accountItemProps = spec.components.schemas.AdminAccountWireItem?.properties as Record<string, unknown>
    expect(poolSummaryProps).toHaveProperty('zero_quota_count')
    expect(chSummaryProps).toHaveProperty('zero_quota_count')
    expect(accountItemProps).toHaveProperty('meter_kind')
    expect(accountItemProps).toHaveProperty('quota_state')
    expect(accountItemProps).toHaveProperty('quota_value')
    expect(spec.components.schemas).toHaveProperty('OverviewStatsResponse')
    expect(spec.components.schemas).toHaveProperty('MonitorRealtimeResponse')
    expect(spec.components.schemas).toHaveProperty('AccountIdsOpaqueResponse')

    // 核对 GET /api/accounts 可选 generation 与 POST /api/accounts/update 可选 notes
    const accountsListProps = spec.components.schemas.AccountsListResponse?.properties as Record<string, unknown>
    expect(accountsListProps).toHaveProperty('generation')
    const accountUpdateReqProps = spec.components.schemas.AccountUpdateRequest?.properties as Record<string, unknown>
    expect(accountUpdateReqProps).toHaveProperty('notes')

    // 核对 F3 关键 Schema 属性与约束：应用密钥、代理列表同快照 generation、代理运行态与共享设置代理切片
    const apiKeyItemProps = spec.components.schemas.APIKeyPublicItem?.properties as Record<string, unknown>
    for (const prop of [
      'id',
      'name',
      'key_prefix',
      'enabled',
      'allowed_channels',
      'allowed_routes',
      'ip_allow',
      'ip_deny',
      'created_at',
      'rotated_at',
      'last_used_at',
      'usage_summary',
    ]) {
      expect(apiKeyItemProps).toHaveProperty(prop)
    }
    const apiKeySecretRespProps = spec.components.schemas.APIKeySecretWriteResponse?.properties as Record<string, unknown>
    for (const prop of [
      'key',
      'item',
      'items',
      'generation',
      'current_generation',
      'previous_generation',
      'idempotent',
      'degraded',
    ]) {
      expect(apiKeySecretRespProps).toHaveProperty(prop)
    }

    // 签发与轮换端点全部响应均声明 Cache-Control: no-store
    for (const secretPath of ['/api/keys', '/api/keys/{id}/rotate']) {
      const postOp = spec.paths[secretPath]?.post
      expect(postOp).toBeDefined()
      for (const resp of Object.values(postOp?.responses ?? {})) {
        expect(resp.headers?.['Cache-Control']?.$ref).toBe(
          '#/components/headers/CacheControlNoStore',
        )
      }
      expect(postOp?.responses).toHaveProperty('409')
    }

    // PATCH 与兼容 POST /api/keys/{id} 共用更新请求与响应 Schema
    expect(
      spec.paths['/api/keys/{id}']?.patch?.requestBody?.content?.['application/json']?.schema?.$ref,
    ).toBe('#/components/schemas/APIKeyUpdateRequest')
    expect(
      spec.paths['/api/keys/{id}']?.post?.requestBody?.content?.['application/json']?.schema?.$ref,
    ).toBe('#/components/schemas/APIKeyUpdateRequest')
    expect(
      spec.paths['/api/keys/{id}']?.patch?.responses?.['200']?.content?.['application/json']?.schema?.$ref,
    ).toBe('#/components/schemas/APIKeyUpdateResponse')
    expect(
      spec.paths['/api/keys/{id}']?.post?.responses?.['200']?.content?.['application/json']?.schema?.$ref,
    ).toBe('#/components/schemas/APIKeyUpdateResponse')

    // 三个 F3 DELETE 端点显式声明可选 JSON 控制请求体（expected_generation / idempotency_key）
    for (const [delPath, expectedRef] of [
      ['/api/keys/{id}', '#/components/schemas/APIKeyControlMetaRequest'],
      ['/api/proxy/profiles/{profile_id}', '#/components/schemas/ProxyControlMetaRequest'],
      ['/api/proxy/groups/{group_id}', '#/components/schemas/ProxyControlMetaRequest'],
    ] as const) {
      const delOp = spec.paths[delPath]?.delete
      expect(delOp?.requestBody?.required).toBe(false)
      expect(delOp?.requestBody?.content?.['application/json']?.schema?.$ref).toBe(
        expectedRef,
      )
    }

    // 代理编辑列表声明可选同快照 generation；代理聚合与运行态结构完整
    const proxyProfilesProps = spec.components.schemas.ProxyProfilesListResponse?.properties as Record<string, unknown>
    const proxyGroupsProps = spec.components.schemas.ProxyGroupsListResponse?.properties as Record<string, unknown>
    expect(proxyProfilesProps).toHaveProperty('profiles')
    expect(proxyProfilesProps).toHaveProperty('generation')
    expect(spec.components.schemas.ProxyProfilesListResponse?.required).toEqual(['profiles'])
    expect(proxyGroupsProps).toHaveProperty('groups')
    expect(proxyGroupsProps).toHaveProperty('generation')
    expect(spec.components.schemas.ProxyGroupsListResponse?.required).toEqual(['groups'])

    const proxyRuntimeProps = spec.components.schemas.ProxyRuntimeResponse?.properties as Record<string, unknown>
    expect(proxyRuntimeProps).toHaveProperty('runtime')
    expect(proxyRuntimeProps).toHaveProperty('status')
    expect(spec.components.schemas).toHaveProperty('ProxyRegistrySnapshotResponse')

    // 代理连通性只读探测 POST /api/proxy/test 声明请求/响应 Schema 及 Cache-Control: no-store
    const proxyTestPost = spec.paths['/api/proxy/test']?.post
    expect(proxyTestPost?.requestBody?.required).toBe(true)
    expect(
      proxyTestPost?.requestBody?.content?.['application/json']?.schema?.$ref,
    ).toBe('#/components/schemas/ProxyTestRequest')
    expect(
      proxyTestPost?.responses?.['200']?.content?.['application/json']?.schema?.$ref,
    ).toBe('#/components/schemas/ProxyTestResponse')
    for (const resp of Object.values(proxyTestPost?.responses ?? {})) {
      expect(resp.headers?.['Cache-Control']?.$ref).toBe(
        '#/components/headers/CacheControlNoStore',
      )
    }
    const proxyTestRespProps = spec.components.schemas.ProxyTestResponse?.properties as Record<string, unknown>
    for (const prop of [
      'reachable',
      'status',
      'latency_ms',
      'masked_proxy',
      'reason',
      'checked_at',
    ]) {
      expect(proxyTestRespProps).toHaveProperty(prop)
    }
    expect(
      parseProxyTestResponse({
        reachable: false,
        status: 502,
        latency_ms: 42,
        masked_proxy: 'http://alice:s3cret@10.0.0.8:8080',
        reason: 'proxy error http://alice:s3cret@10.0.0.8:8080',
        checked_at: '2026-12-31T10:00:00Z',
      }),
    ).toEqual({
      reachable: false,
      status: 502,
      latencyMs: 42,
      maskedProxy: 'http://[REDACTED]@10.0.0.8:8080',
      reason: 'proxy error http://[REDACTED]@10.0.0.8:8080',
      checkedAt: '2026-12-31T10:00:00Z',
    })

    // 共享 /api/settings 契约声明代理字段且允许 F5 扩展
    const settingsCfgSchema = spec.components.schemas.AdminSettingsConfig
    const settingsPatchSchema = spec.components.schemas.AdminSettingsPatch
    const settingsCfgProps = settingsCfgSchema?.properties as Record<string, unknown>
    const settingsPatchProps = settingsPatchSchema?.properties as Record<string, unknown>
    expect(settingsCfgSchema?.additionalProperties).toBe(true)
    expect(settingsPatchSchema?.additionalProperties).toBe(true)
    for (const prop of ['proxy', 'fallback_proxy', 'proxy_runtime']) {
      expect(settingsCfgProps).toHaveProperty(prop)
      expect(settingsPatchProps).toHaveProperty(prop)
    }
    const settingsUpdateRespProps = spec.components.schemas.AdminSettingsUpdateResponse?.properties as Record<string, unknown>
    for (const prop of [
      'config',
      'generation',
      'previous_generation',
      'apply_mode',
      'idempotent',
      'degraded',
    ]) {
      expect(settingsUpdateRespProps).toHaveProperty(prop)
    }

    // 核对 F4/C05 关键扩展与契约：
    // 1) C05 开放独立 /storage 节点配置后，AdminSettingsConfig 与 AdminSettingsPatch 均显式声明 image_storage
    expect(settingsCfgProps).toHaveProperty('image_storage')
    expect(settingsPatchProps).toHaveProperty('image_storage')
    const imgStorageSummary = spec.components.schemas.AdminSettingsImageStorageSummary
    const imgStorageNodeSummary = spec.components.schemas.AdminSettingsImageStorageNodeSummary
    expect(imgStorageSummary?.additionalProperties).toBe(true)
    expect(imgStorageSummary?.properties).toHaveProperty('default_node_id')
    expect(imgStorageSummary?.properties).toHaveProperty('nodes')
    expect(imgStorageNodeSummary?.additionalProperties).toBe(true)
    expect(imgStorageNodeSummary?.required).toEqual(['id', 'name', 'enabled'])

    // 2) /api/logs 丰富 SystemLogItem / SystemLogDetail 同时保留 F1 概览统计字段
    const logsListProps = spec.components.schemas.LogsListResponse?.properties as Record<
      string,
      { items?: { $ref?: string } }
    >
    expect(logsListProps.items?.items?.$ref).toBe('#/components/schemas/SystemLogItem')
    const sysLogDetailProps = spec.components.schemas.SystemLogDetail?.properties as Record<string, unknown>
    for (const prop of ['endpoint', 'model', 'status', 'task_id', 'channel', 'caller_kind', 'api_key_id']) {
      expect(sysLogDetailProps).toHaveProperty(prop)
    }

    // 3) POST /api/diagnostics/images 同时声明 application/json 与 multipart/form-data、413 及诊断错误信封
    const diagPost = spec.paths['/api/diagnostics/images']?.post
    expect(diagPost?.requestBody?.required).toBe(true)
    expect(diagPost?.requestBody?.content?.['application/json']?.schema?.$ref).toBe(
      '#/components/schemas/DiagnosticsImageJsonRequest',
    )
    expect(diagPost?.requestBody?.content?.['multipart/form-data']?.schema?.$ref).toBe(
      '#/components/schemas/DiagnosticsImageMultipartRequest',
    )
    expect(diagPost?.responses?.['413']).toBeDefined()
    expect(
      diagPost?.responses?.['413']?.content?.['application/json']?.schema?.$ref,
    ).toBe('#/components/schemas/ErrorDetailEnvelope')
    const diagMultipartProps = spec.components.schemas.DiagnosticsImageMultipartRequest
      ?.properties as Record<string, { type?: string; items?: { format?: string }; format?: string }>
    expect(diagMultipartProps.image?.type).toBe('array')
    expect(diagMultipartProps.image?.items?.format).toBe('binary')
    expect(diagMultipartProps.mask?.format).toBe('binary')
    const diagErrProps = spec.components.schemas.DiagnosticErrorDetailObject?.properties as Record<string, unknown>
    for (const prop of ['error', 'code', 'type', 'elapsed_ms', 'retry_after_secs']) {
      expect(diagErrProps).toHaveProperty(prop)
    }

    // 4) 待核验与图片任务强制 Cache-Control: no-store，且 PendingVerificationItem 与裁决摘要严格分离
    for (const noStoreGetPath of [
      '/api/image-tasks',
      '/api/image-tasks/{id}',
      '/api/diagnostics/pending-verifications',
    ]) {
      const getOp = spec.paths[noStoreGetPath]?.get
      expect(getOp).toBeDefined()
      for (const resp of Object.values(getOp?.responses ?? {})) {
        expect(resp.headers?.['Cache-Control']?.$ref).toBe(
          '#/components/headers/CacheControlNoStore',
        )
      }
      const headOp = spec.paths[noStoreGetPath]?.head
      expect(headOp).toBeDefined()
      for (const resp of Object.values(headOp?.responses ?? {})) {
        expect(typeof resp.$ref).toBe('string')
        const refName = (resp.$ref ?? '').replace('#/components/responses/', '')
        const resolved = spec.components.responses[refName] as {
          headers?: Record<string, { $ref?: string }>
        }
        expect(resolved?.headers?.['Cache-Control']?.$ref).toBe(
          '#/components/headers/CacheControlNoStore',
        )
      }
    }
    const resolvePost = spec.paths['/api/diagnostics/pending-verifications/{id}/resolve']?.post
    expect(resolvePost).toBeDefined()
    for (const resp of Object.values(resolvePost?.responses ?? {})) {
      expect(resp.headers?.['Cache-Control']?.$ref).toBe(
        '#/components/headers/CacheControlNoStore',
      )
    }
    expect(
      resolvePost?.responses?.['200']?.content?.['application/json']?.schema?.$ref,
    ).toBe('#/components/schemas/ResolvePendingVerificationResponse')
    expect(resolvePost?.responses?.['404']?.description).toContain('invalid_request')
    expect(resolvePost?.responses?.['404']?.description).toContain('not_found')
    const pendingItemSchema = spec.components.schemas.PendingVerificationItem
    const resolvedSummarySchema = spec.components.schemas.PendingVerificationResolvedSummary
    expect(pendingItemSchema?.required).toContain('resolution_token')
    expect(pendingItemSchema?.properties).toHaveProperty('resolution_token')
    expect(resolvedSummarySchema?.required).not.toContain('resolution_token')
    expect(resolvedSummarySchema?.properties).not.toHaveProperty('resolution_token')

    // 5) /api/logs/delete、/api/images/tags 与 /api/images/tags/{tag} 建模控制字段与返回字段
    const logsDelReqProps = spec.components.schemas.LogsDeleteRequest?.properties as Record<string, unknown>
    expect(logsDelReqProps).toHaveProperty('ids')
    expect(logsDelReqProps).toHaveProperty('expected_generation')
    expect(logsDelReqProps).toHaveProperty('idempotency_key')
    const logsDelRespProps = spec.components.schemas.LogsDeleteResponse?.properties as Record<string, unknown>
    for (const prop of [
      'removed',
      'generation',
      'current_generation',
      'previous_generation',
      'idempotent',
      'degraded',
      'snapshot_id',
    ]) {
      expect(logsDelRespProps).toHaveProperty(prop)
    }

    const setTagsReqProps = spec.components.schemas.GallerySetTagsRequest?.properties as Record<string, unknown>
    for (const prop of ['path', 'tags', 'expected_generation', 'idempotency_key']) {
      expect(setTagsReqProps).toHaveProperty(prop)
    }
    const delTagOp = spec.paths['/api/images/tags/{tag}']?.delete
    expect(delTagOp?.requestBody?.required).toBe(false)
    expect(delTagOp?.requestBody?.content?.['application/json']?.schema?.$ref).toBe(
      '#/components/schemas/GalleryTagsControlMetaRequest',
    )
    const delTagRespProps = spec.components.schemas.GalleryDeleteTagResponse?.properties as Record<string, unknown>
    for (const prop of [
      'ok',
      'removed_from',
      'generation',
      'current_generation',
      'previous_generation',
      'idempotent',
      'degraded',
      'snapshot_id',
    ]) {
      expect(delTagRespProps).toHaveProperty(prop)
    }

    // 6) 模型目录、运行日志、图库存储运维关键 Schema 存在，且图片任务与待核验 page_size 支持 20/50/100/200/500
    const imageTaskListPageSizeSchema = (
      spec.components.schemas.ImageTaskListResponse?.properties as Record<
        string,
        { enum?: unknown }
      >
    )?.page_size
    const pendingListPageSizeSchema = (
      spec.components.schemas.PendingVerificationListResponse
        ?.properties as Record<string, { enum?: unknown }>
    )?.page_size
    expect(imageTaskListPageSizeSchema?.enum).toEqual([20, 50, 100, 200, 500])
    expect(pendingListPageSizeSchema?.enum).toEqual([20, 50, 100, 200, 500])
    for (const schemaName of [
      'RuntimeLogsListResponse',
      'ImageTaskListResponse',
      'ImageTaskDetailResponse',
      'GalleryListResponse',
      'GalleryStorageStatsResponse',
      'MediaReconcileResponse',
      'MediaSyncStatusResponse',
      'MediaSyncHistoryResponse',
      'MediaSyncRetryResponse',
      'MediaRetentionRunResponse',
      'ModelCatalogResponse',
      // C07 备份恢复独立工作区与远端 R2 配置 Schema
      'BackupsListResponse',
      'BackupCreateRequest',
      'BackupCreateResponse',
      'BackupUploadResponse',
      'BackupInspectRequest',
      'BackupInspectResponse',
      'BackupRestoreRequest',
      'BackupRestoreResponse',
      'AdminSettingsBackup',
      'AdminSettingsBackupPatch',
    ]) {
      expect(spec.components.schemas).toHaveProperty(schemaName)
    }

    // C07 全部 8 个 /api/backups* 端点响应均声明 Cache-Control: no-store，且 AdminSettingsBackup* 声明 has_access_key_id
    for (const [bPath, methods] of [
      ['/api/backups', ['get', 'head', 'post']],
      ['/api/backups/upload', ['post']],
      ['/api/backups/inspect', ['post']],
      ['/api/backups/restore', ['post']],
      ['/api/backups/{id}/download', ['get', 'head']],
    ] as const) {
      for (const method of methods) {
        const op = spec.paths[bPath]?.[method]
        expect(op, `missing ${method.toUpperCase()} ${bPath}`).toBeDefined()
        for (const [status, resp] of Object.entries(op?.responses ?? {})) {
          if (resp.$ref) continue
          expect(
            resp.headers?.['Cache-Control']?.$ref,
            `${method.toUpperCase()} ${bPath} ${status} must declare CacheControlNoStore`,
          ).toBe('#/components/headers/CacheControlNoStore')
        }
      }
    }
    const backupViewProps = spec.components.schemas.AdminSettingsBackup
      ?.properties as Record<string, unknown>
    const backupPatchProps = spec.components.schemas.AdminSettingsBackupPatch
      ?.properties as Record<string, unknown>
    for (const prop of [
      'access_key_id',
      'has_access_key_id',
      'secret_access_key',
      'has_secret_access_key',
      'passphrase',
      'has_passphrase',
    ]) {
      expect(backupViewProps).toHaveProperty(prop)
      expect(backupPatchProps).toHaveProperty(prop)
    }

    // 空号池下 Go 可能将 all_models / image_models / models 序列化为 null，OpenAPI 必须显式允许 ["array", "null"]
    const modelCatalogProps = spec.components.schemas.ModelCatalogResponse
      ?.properties as Record<string, { type?: unknown }>
    expect(modelCatalogProps.all_models?.type).toEqual(['array', 'null'])
    expect(modelCatalogProps.image_models?.type).toEqual(['array', 'null'])
    const modelCatalogLineProps = spec.components.schemas.ModelCatalogLine
      ?.properties as Record<string, { type?: unknown }>
    expect(modelCatalogLineProps.models?.type).toEqual(['array', 'null'])

    const normalizedEmptyCatalog = parseModelCatalogResponse({
      object: 'model_catalog',
      openai_models_endpoint: '/v1/models',
      source: { image: 'empty' },
      image_models: null,
      all_models: null,
      lines: [
        {
          channel_id: 'chatgpt',
          line_id: 'web',
          enabled: true,
          wired: true,
          status: 'unconfigured',
          configured_accounts: 0,
          available_accounts: 0,
          supports_image: true,
          supports_edit: true,
          models: null,
        },
      ],
    })
    expect(normalizedEmptyCatalog.imageModels).toEqual([])
    expect(normalizedEmptyCatalog.allModels).toEqual([])
    expect(normalizedEmptyCatalog.lines[0]?.models).toEqual([])

    const headPaths: string[] = []
    for (const [routePath, item] of Object.entries(spec.paths)) {
      if (item.head) {
        headPaths.push(routePath)
        const responses = item.head.responses ?? {}
        expect(Object.keys(responses).length).toBeGreaterThan(0)
        for (const respRaw of Object.values(responses)) {
          const respObj = respRaw as Record<string, unknown>
          if (typeof respObj.$ref === 'string') {
            const refName = respObj.$ref.replace('#/components/responses/', '')
            const resolved = spec.components.responses[refName]
            expect(resolved).toBeDefined()
            expect(resolved).not.toHaveProperty('content')
          } else {
            expect(respObj).not.toHaveProperty('content')
          }
        }
      }
    }

    // 核对 C02 账号并行作业与统一管理操作契约：6 路径 / 9 操作、202 新建 / 200 重放与 Cache-Control: no-store
    const submitOp = spec.paths['/api/account-jobs']?.post
    expect(submitOp?.requestBody?.required).toBe(true)
    expect(
      submitOp?.requestBody?.content?.['application/json']?.schema?.$ref,
    ).toBe('#/components/schemas/AccountJobSubmitRequest')
    expect(
      submitOp?.responses?.['202']?.content?.['application/json']?.schema?.$ref,
    ).toBe('#/components/schemas/AccountJobSubmitResponse')
    expect(
      submitOp?.responses?.['200']?.content?.['application/json']?.schema?.$ref,
    ).toBe('#/components/schemas/AccountJobSubmitResponse')
    expect(submitOp?.responses).toHaveProperty('409')
    expect(submitOp?.responses).toHaveProperty('429')
    for (const c02PostPath of [
      '/api/account-jobs/preview',
      '/api/account-jobs',
      '/api/admin-operations/{id}/cancel',
    ]) {
      const postOp = spec.paths[c02PostPath]?.post
      expect(postOp).toBeDefined()
      for (const resp of Object.values(postOp?.responses ?? {})) {
        expect(resp.headers?.['Cache-Control']?.$ref).toBe(
          '#/components/headers/CacheControlNoStore',
        )
      }
    }
    for (const schemaName of [
      'AccountJobPreviewRequest',
      'AccountJobPreviewResponse',
      'AccountJobSubmitRequest',
      'AccountJobSubmitResponse',
      'AdminOperationHeader',
      'AdminOperationCounts',
      'AdminOperationItem',
      'AdminOperationEvent',
      'AdminOperationsListResponse',
      'AdminOperationDetailResponse',
      'AdminOperationItemsResponse',
      'AdminOperationCancelResponse',
      'CallRecordSummary',
      'CallRecordsSummary',
      'CallCaptureHealth',
      'CallRecordsListResponse',
      'CallRecordDetailResponse',
      'CallRecordsDeleteRequest',
      'CallRecordsDeleteResponse',
      'StorageInfoResponse',
      'WebDAVTestRequest',
      'WebDAVTestResponse',
      'MediaSyncJobItem',
      'MediaSyncJobsSummary',
      'MediaSyncBatchSummary',
      'MediaSyncJobsListResponse',
      'SecurityIPAccessList',
      'SecurityIPPolicyResponse',
      'SecurityIPPolicyUpdateRequest',
      'SecurityIPPolicyUpdateResponse',
      'AdminSettingsImageErrorMessages',
      'AdminSettingsChatGPTChannel',
      'AdminSettingsVivifyChannel',
      'AdminSettingsIglyChannel',
      'AdminSettingsChannels',
    ]) {
      expect(spec.components.schemas).toHaveProperty(schemaName)
    }

    expect(headPaths.sort()).toEqual([
      '/api/account-groups',
      '/api/accounts',
      '/api/accounts/ids',
      '/api/accounts/summary',
      '/api/admin-operations',
      '/api/admin-operations/{id}',
      '/api/admin-operations/{id}/items',
      '/api/backups',
      '/api/backups/{id}/download',
      '/api/calls',
      '/api/calls/{id}',
      '/api/channel-usage',
      '/api/channels',
      '/api/diagnostics/pending-verifications',
      '/api/image-tasks',
      '/api/image-tasks/{id}',
      '/api/images',
      '/api/images/storage',
      '/api/images/sync/jobs',
      '/api/images/sync/status',
      '/api/images/tags',
      '/api/keys',
      '/api/logs',
      '/api/model-catalog',
      '/api/monitor/realtime',
      '/api/monitor/realtime/{call_id}',
      '/api/overview/stats',
      '/api/proxy',
      '/api/proxy/groups',
      '/api/proxy/profiles',
      '/api/proxy/runtime',
      '/api/runtime-logs',
      '/api/security/ip-policy',
      '/api/settings',
      '/api/storage/info',
      '/api/tasks',
      '/api/tasks/{id}',
      '/api/usage',
      '/auth/setup',
      '/auth/status',
    ])
  })
})

describe('Setup & Auth consumer Zod schemas (GET/POST /auth/setup, /auth/status, /auth/login, /auth/logout, /api/auth/password)', () => {
  it('accepts valid installed, interrupted, and needs_setup states from GET /auth/setup', () => {
    expect(
      parseSetupStatusResponse({
        installed: true,
        needs_setup: false,
      }),
    ).toEqual({
      state: 'installed',
      installed: true,
      needsSetup: false,
      interrupted: false,
    })

    expect(
      parseSetupStatusResponse({
        installed: false,
        needs_setup: false,
        interrupted: true,
      }),
    ).toEqual({
      state: 'interrupted',
      installed: false,
      needsSetup: false,
      interrupted: true,
    })

    expect(
      parseSetupStatusResponse({
        installed: false,
        needs_setup: true,
        database: {
          backend: 'postgres',
          backend_managed_by_env: true,
          dsn_managed_by_env: false,
          supported_backends: ['sqlite', 'mysql', 'postgres'],
        },
      }),
    ).toEqual({
      state: 'needs_setup',
      installed: false,
      needsSetup: true,
      interrupted: false,
      database: {
        backend: 'postgres',
        backendManagedByEnv: true,
        dsnManagedByEnv: false,
        supportedBackends: ['sqlite', 'mysql', 'postgres'],
      },
    })
  })

  it('rejects contradictory or incomplete GET /auth/setup responses', () => {
    const invalidPayloads = [
      { installed: true, needs_setup: true },
      { installed: true, needs_setup: false, interrupted: true },
      {
        installed: false,
        needs_setup: true,
        interrupted: true,
        database: {
          backend: 'sqlite',
          backend_managed_by_env: false,
          dsn_managed_by_env: false,
          supported_backends: ['sqlite'],
        },
      },
      { installed: false, needs_setup: false },
      { installed: false, needs_setup: false, interrupted: false },
      { installed: false, needs_setup: true },
      {
        installed: false,
        needs_setup: true,
        database: {
          backend: 'sqlite',
          backend_managed_by_env: false,
          dsn_managed_by_env: false,
          supported_backends: [],
        },
      },
      {
        installed: false,
        needs_setup: true,
        database: {
          backend: 'mysql',
          backend_managed_by_env: false,
          dsn_managed_by_env: false,
          supported_backends: ['sqlite', 'postgres'],
        },
      },
    ]

    for (const payload of invalidPayloads) {
      expect(() => parseSetupStatusResponse(payload)).toThrow()
    }
  })

  it('validates POST /auth/setup success response strictly', () => {
    expect(
      parseSetupSubmitResponse({
        ok: true,
        installed: true,
        needs_setup: false,
      }),
    ).toEqual({
      ok: true,
      installed: true,
      needsSetup: false,
    })

    expect(() =>
      parseSetupSubmitResponse({ ok: true, installed: false, needs_setup: true }),
    ).toThrow()
  })

  it('validates GET /auth/status distinguishing 200 authenticated=false from valid sessions and rejecting missing csrf_token', () => {
    expect(
      parseAuthStatusResponse({
        ok: false,
        authenticated: false,
      }),
    ).toEqual({
      ok: false,
      authenticated: false,
    })

    expect(
      parseAuthStatusResponse({
        ok: true,
        authenticated: true,
        csrf_token: 'synthetic-csrf-token-001',
        version: '1.0.0',
      }),
    ).toEqual({
      ok: true,
      authenticated: true,
      csrfToken: 'synthetic-csrf-token-001',
      version: '1.0.0',
    })

    // 矛盾组合与缺 csrf_token / version 一律拒绝
    expect(() =>
      parseAuthStatusResponse({ ok: true, authenticated: false }),
    ).toThrow()
    expect(() =>
      parseAuthStatusResponse({
        ok: false,
        authenticated: true,
        csrf_token: 'tok',
        version: '1.0.0',
      }),
    ).toThrow()
    expect(() =>
      parseAuthStatusResponse({
        ok: true,
        authenticated: true,
        version: '1.0.0',
      }),
    ).toThrow()
    expect(() =>
      parseAuthStatusResponse({
        ok: true,
        authenticated: true,
        csrf_token: '   ',
        version: '1.0.0',
      }),
    ).toThrow()
    expect(() =>
      parseAuthStatusResponse({
        ok: true,
        authenticated: true,
        csrf_token: 'tok',
        version: '',
      }),
    ).toThrow()
  })

  it('validates POST /auth/login, POST /auth/logout, and POST /api/auth/password responses', () => {
    expect(
      parseLoginResponse({
        ok: true,
        authenticated: true,
        csrf_token: 'synthetic-login-csrf',
        version: '1.0.0',
      }),
    ).toEqual({
      ok: true,
      authenticated: true,
      csrfToken: 'synthetic-login-csrf',
      version: '1.0.0',
    })
    expect(() =>
      parseLoginResponse({ ok: false, authenticated: false }),
    ).toThrow()
    expect(() =>
      parseLoginResponse({
        ok: true,
        authenticated: true,
        csrf_token: '',
        version: '1.0.0',
      }),
    ).toThrow()

    expect(parseOkResponse({ ok: true })).toEqual({ ok: true })
    expect(() => parseOkResponse({ ok: false })).toThrow()
    expect(() => parseOkResponse({})).toThrow()
  })
})

describe('Overview & Accounts read-only consumer schemas (/api/channels, /api/accounts/summary, /api/account-groups, /api/logs)', () => {
  it('parses GET /api/channels and strips unconsumed metadata', () => {
    const parsed = parseChannelsResponse({
      channels: [
        {
          id: 'chatgpt',
          name: 'ChatGPT',
          short_name: 'ChatGPT',
          enabled: true,
          meter_kind: 'quota',
          credential_type: 'oauth_token',
          capabilities: ['image'],
          image_families: ['gpt-image'],
          image_models: ['gpt-image-2.6'],
          account_count: 5,
          healthy_count: 4,
          normal_count: 4,
          circuit: { open: false, until: 0, fail_count: 0 },
          config_ns: 'chatgpt',
        },
        {
          id: 'vivify',
          name: 'Vivify',
          short_name: 'Vivify',
          enabled: true,
          meter_kind: 'credits',
          credential_type: 'cookie',
          capabilities: ['image'],
          image_families: ['vivify'],
          image_models: ['vivify-wan-2.7-image'],
          account_count: 2,
          healthy_count: 1,
          normal_count: 1,
          credits_total: 120,
        },
      ],
    })

    expect(parsed.channels).toHaveLength(2)
    expect(parsed.channels[0]?.creditsTotal).toBeUndefined()
    expect(parsed.channels[1]?.creditsTotal).toBe(120)
    expect(parsed.channels[0]).not.toHaveProperty('circuit')
    expect(parsed.channels[0]).not.toHaveProperty('config_ns')

    expect(() =>
      parseChannelsResponse({
        channels: [{ id: 'chatgpt', meter_kind: 'tokens' }],
      }),
    ).toThrow()
  })

  it('parses GET /api/accounts/summary while preserving zero vs omitted vs unknown meters', () => {
    const parsed = parseAccountPoolSummaryResponse({
      as_of: '2026-12-29T08:00:00Z',
      total: 4,
      by_status: { normal: 2, limited: 1, abnormal: 1, disabled: 0 },
      by_channel: {
        chatgpt: {
          channel_id: 'chatgpt',
          meter: 'quota',
          total: 2,
          by_status: { normal: 1, limited: 0, abnormal: 1, disabled: 0 },
          quota_total: 0,
          unlimited_quota_count: 1,
          unknown_quota_count: 0,
        },
        vivify: {
          channel_id: 'vivify',
          meter: 'credits',
          total: 2,
          by_status: { normal: 1, limited: 1, abnormal: 0, disabled: 0 },
          credits_total: 45,
          unknown_quota_count: 1,
        },
      },
      total_quota: 0,
      total_credits: 45,
      unlimited_quota_count: 1,
      unknown_quota_count: 1,
    })

    expect(parsed.total).toBe(4)
    expect(parsed.byChannel.chatgpt?.quotaTotal).toBe(0)
    expect(parsed.byChannel.chatgpt?.creditsTotal).toBeUndefined()
    expect(parsed.byChannel.vivify?.creditsTotal).toBe(45)
    expect(parsed.byChannel.vivify?.quotaTotal).toBeUndefined()
    expect(parsed.byChannel.vivify?.unlimitedQuotaCount).toBeUndefined()

    expect(() =>
      parseAccountPoolSummaryResponse({
        as_of: 'not-a-date',
        total: 0,
        by_status: { normal: 0, limited: 0, abnormal: 0, disabled: 0 },
        by_channel: {},
        total_quota: 0,
        total_credits: 0,
        unlimited_quota_count: 0,
        unknown_quota_count: 0,
      }),
    ).toThrow()
  })

  it('parses GET /api/account-groups keeping only id/name and dropping all proxy details', () => {
    const parsed = parseAccountGroupsResponse({
      groups: [
        {
          id: 'prod-pool',
          name: '生产主力组',
          enabled: true,
          account_count: 12,
          notes: 'internal note',
          proxy: 'http://secret-user:secret-pass@proxy.internal:8080',
          proxy_group_id: 'pg-east',
        },
      ],
      proxy_groups: [
        {
          id: 'pg-east',
          name: 'East Exit',
          proxies: ['socks5://u:p@10.0.0.2:1080'],
        },
      ],
    })

    expect(parsed).toEqual({
      groups: [{ id: 'prod-pool', name: '生产主力组' }],
    })
    const serialized = JSON.stringify(parsed)
    expect(serialized).not.toContain('proxy')
    expect(serialized).not.toContain('secret-user')
    expect(serialized).not.toContain('pg-east')
    expect(serialized).not.toContain('10.0.0.2')

    expect(() => parseAccountGroupsResponse({ groups: [{ id: '' }] })).toThrow()
  })

  it('parses GET /api/logs with sql/window/mixed/unknown scopes while discarding items and facets.accounts', () => {
    const baseFixture = {
      items: [
        {
          id: 'log-1',
          account: 'sensitive-account-identifier',
          prompt: 'private prompt body',
        },
      ],
      total: 100,
      limit: 1,
      offset: 0,
      has_more: true,
      facets_scope: 'sql',
      stats_scope: 'sql',
      total_scope: 'sql',
      facets: {
        statuses: { success: 88, failed: 12 },
        endpoints: { '/v1/images/generations': 100 },
        models: {
          'gpt-image-2.6': 60,
          'vivify-wan-2.7-image': 25,
          '': 10,
          'igly-flash': 0,
        },
        accounts: {
          'acc-secret-1': 70,
          'acc-secret-2': 30,
        },
      },
      stats: {
        total: 100,
        success: 88,
        failed: 9,
        limited: 3,
        image: 95,
      },
    }

    const sqlParsed = parseLogsOverviewResponse(baseFixture)
    expect(sqlParsed.scopeState).toBe('sql')
    expect(sqlParsed.total).toBe(100)
    expect(sqlParsed.stats).toEqual({
      total: 100,
      success: 88,
      failed: 9,
      limited: 3,
      image: 95,
    })
    expect(sqlParsed.modelCounts).toEqual([
      { model: 'gpt-image-2.6', count: 60 },
      { model: 'vivify-wan-2.7-image', count: 25 },
    ])
    expect(sqlParsed.namedModelCallsTotal).toBe(85)
    expect(sqlParsed).not.toHaveProperty('items')
    const serialized = JSON.stringify(sqlParsed)
    expect(serialized).not.toContain('sensitive-account-identifier')
    expect(serialized).not.toContain('acc-secret-1')
    expect(serialized).not.toContain('private prompt body')

    const windowParsed = parseLogsOverviewResponse({
      ...baseFixture,
      facets_scope: 'window',
      stats_scope: 'window',
      total_scope: 'window',
    })
    expect(windowParsed.scopeState).toBe('window')

    const mixedParsed = parseLogsOverviewResponse({
      ...baseFixture,
      facets_scope: 'sql',
      stats_scope: 'window',
      total_scope: 'sql',
    })
    expect(mixedParsed.scopeState).toBe('unavailable')

    const unknownParsed = parseLogsOverviewResponse({
      ...baseFixture,
      facets_scope: 'partial',
      stats_scope: 'partial',
      total_scope: 'partial',
    })
    expect(unknownParsed.scopeState).toBe('unavailable')

    expect(() =>
      parseLogsOverviewResponse({
        ...baseFixture,
        stats: { total: -1, success: 0, failed: 0, limited: 0, image: 0 },
      }),
    ).toThrow()
  })
})

describe('Account list whitelist security projection (GET /api/accounts)', () => {
  it('strips all 4 upstream credentials, proxies, raw errors, and nested secrets while preserving safe operational metadata', () => {
    const SYNTHETIC_JWT =
      'eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJzeW50aGV0aWMtdXNlciJ9.syntheticSignatureXYZ'
    const SYNTHETIC_REFRESH = 'rt_synthetic_refresh_secret_987654'
    const SYNTHETIC_SESSION = 'sess_synthetic_token_abcdef123456'
    const SYNTHETIC_COOKIE_VAL = '__Secure-next-auth.session-token=syntheticCookieSecret; cf_clearance=cf_secret_777'
    const SYNTHETIC_PROXY = 'http://proxy_admin:SuperSecretProxyPwd@203.0.113.10:8080'
    const SYNTHETIC_RAW_ERR = 'upstream 401 Bearer secret-leaked-in-error-body'
    const SYNTHETIC_NESTED = 'nested-secret-marker-should-never-appear'

    const wirePayload = {
      items: [
        {
          id: 'token:a1b2c3d4e5',
          email: 'alice.operator@example.test',
          channel_id: 'chatgpt',
          source_type: 'codex',
          is_codex: true,
          enabled: true,
          status: '正常',
          effective_status: 'limited',
          reason_code: 'image_cooldown',
          group_id: 'grp-main',
          quota: -1,
          daily_image_count: 14,
          image_cooldown_until: '2026-12-29T09:15:00Z',
          upload_cooldown_until: '2026-12-29T09:30:00Z',
          last_remote_checked_at: '2026-12-29T08:50:00Z',
          last_used_at: '2026-12-29T08:55:00Z',
          // 以下全部为应被彻底剥离的敏感/原始字段
          access_token: SYNTHETIC_JWT,
          refresh_token: SYNTHETIC_REFRESH,
          session_token: SYNTHETIC_SESSION,
          cookie: {
            '__Secure-next-auth.session-token': 'syntheticCookieSecret',
            cf_clearance: 'cf_secret_777',
          },
          proxy: SYNTHETIC_PROXY,
          last_error: SYNTHETIC_RAW_ERR,
          verification_reason: 'raw HTML captcha detail with secret',
          nested_debug: {
            token: SYNTHETIC_NESTED,
            raw_cookie: SYNTHETIC_COOKIE_VAL,
          },
        },
        {
          id: 'acc-vivify-02',
          // 即使服务端错误地把 JWT/Bearer/Cookie 填进 email/user_id，展示标识也必须拒绝并回退脱敏 id
          email: SYNTHETIC_JWT,
          user_id: 'Bearer another-secret-token',
          account_id: SYNTHETIC_COOKIE_VAL,
          channel_id: 'vivify',
          source_type: 'vivify',
          enabled: true,
          effective_status: 'limited',
          reason_code: 'credits_insufficient',
          group_id: '',
          remaining_credits: 0,
          last_remote_checked_at: '2026-12-29T08:40:00Z',
          cookie: SYNTHETIC_COOKIE_VAL,
          session_token: SYNTHETIC_SESSION,
        },
      ],
      total: 2,
      all_total: 10,
      page: 1,
      page_size: 20,
      as_of: '2026-12-29T09:00:00Z',
    }

    const projected = projectAccountsListResponse(
      wirePayload,
      new Map([['grp-main', '主力账号组']]),
    )

    expect(projected.total).toBe(2)
    expect(projected.allTotal).toBe(10)
    expect(projected.page).toBe(1)
    expect(projected.pageSize).toBe(20)
    expect(projected.asOf).toBe('2026-12-29T09:00:00Z')
    expect(projected.items).toHaveLength(2)

    const first = projected.items[0]!
    expect(first.id).toBe('token:a1b2c3d4e5')
    // C02 · A06：管理员已认证账号投影保留完整非凭据邮箱原文，仍严禁透出任何凭据或嵌套敏感字段
    expect(first.identifier).toBe('alice.operator@example.test')
    expect(first.channel).toBe('chatgpt')
    expect(first.routeLine).toBe('codex')
    expect(first.effectiveStatus).toBe('limited')
    expect(first.reasonCode).toBe('image_cooldown')
    expect(first.groupId).toBe('grp-main')
    expect(first.groupName).toBe('主力账号组')
    expect(first.quota).toEqual({
      meter: 'quota',
      kind: 'unlimited',
      unit: 'images_per_day',
      label: '不限',
    })
    expect(first.dailyImageCount).toBe(14)
    expect(first.imageCooldownUntil).toBe('2026-12-29T09:15:00.000Z')
    expect(first.uploadCooldownUntil).toBe('2026-12-29T09:30:00.000Z')
    expect(first.lastCheckedAt).toBe('2026-12-29T08:50:00.000Z')
    expect(first.lastUsedAt).toBe('2026-12-29T08:55:00.000Z')

    const second = projected.items[1]!
    expect(second.id).toBe('acc-vivify-02')
    // JWT / Bearer / Cookie 填入 email/user_id/account_id 仍必须被严格拒绝并回退安全不透明 ID
    expect(second.identifier).toBe('acc-vivify-02')
    expect(looksLikeCredentialString(second.identifier)).toBe(false)
    expect(second.channel).toBe('vivify')
    expect(second.routeLine).toBe('vivify')
    expect(second.groupId).toBeNull()
    expect(second.groupName).toBe('未分组')
    expect(second.quota).toEqual({
      meter: 'credits',
      kind: 'numeric',
      unit: 'credits',
      remaining: 0,
      label: '0 积分',
    })

    // 零残留安全断言：序列化整个投影结果不得出现任何凭据/代理/原始错误/嵌套秘密（6 类秘密全部彻底剥离）
    const serialized = JSON.stringify(projected)
    for (const forbidden of [
      SYNTHETIC_JWT,
      SYNTHETIC_REFRESH,
      SYNTHETIC_SESSION,
      'syntheticCookieSecret',
      'cf_secret_777',
      'SuperSecretProxyPwd',
      '203.0.113.10',
      'secret-leaked-in-error-body',
      'raw HTML captcha detail',
      SYNTHETIC_NESTED,
      'access_token',
      'refresh_token',
      'session_token',
      'nested_debug',
    ]) {
      expect(serialized).not.toContain(forbidden)
    }
  })

  it('rejects accounts with credential-shaped id, removed historical channels, or conflicting channel/source', () => {
    const baseEnvelope = {
      total: 1,
      all_total: 1,
      page: 1,
      page_size: 20,
      as_of: '2026-12-29T09:00:00Z',
    }

    // 原始 JWT 当 id 必须拒绝
    expect(() =>
      projectAccountsListResponse({
        ...baseEnvelope,
        items: [
          {
            id: 'eyJhbGciOiJIUzI1NiJ9.eyJ1IjoxfQ.sigValue123',
            channel_id: 'chatgpt',
            effective_status: 'normal',
          },
        ],
      }),
    ).toThrow()

    // 已删除历史渠道 firefly 绝不静默回落 chatgpt
    expect(() =>
      projectAccountsListResponse({
        ...baseEnvelope,
        items: [
          {
            id: 'acc-legacy-1',
            channel_id: 'firefly',
            effective_status: 'normal',
          },
        ],
      }),
    ).toThrow()

    // channel_id 与 source_type 冲突必须拒绝
    expect(() =>
      projectAccountsListResponse({
        ...baseEnvelope,
        items: [
          {
            id: 'acc-conflict-1',
            channel_id: 'chatgpt',
            source_type: 'vivify',
            effective_status: 'normal',
          },
        ],
      }),
    ).toThrow()

    // 识别器单元测试
    expect(looksLikeCredentialString('Bearer abc.def.ghi')).toBe(true)
    expect(looksLikeCredentialString('session=1; cf_clearance=2')).toBe(true)
    expect(looksLikeCredentialString('token:a1b2c3d4e5')).toBe(false)
    expect(maskDisplayIdentifier('Bearer secret-123')).toBe('已脱敏账号')
  })
})

describe('Safe API error envelope mapping', () => {
  it('maps string/object FastAPI detail and Retry-After to curated Chinese messages without echoing raw secrets', () => {
    const rateLimited = parseApiErrorEnvelope(
      429,
      {
        detail: {
          error: 'RAW SECRET SHOULD NOT LEAK: internal rate key 192.168.1.9',
          code: 'rate_limited',
        },
      },
      '45',
    )
    expect(rateLimited.status).toBe(429)
    expect(rateLimited.code).toBe('rate_limited')
    expect(rateLimited.kind).toBe('rate_limited')
    expect(rateLimited.retryAfterSeconds).toBe(45)
    expect(rateLimited.message).toContain('45')
    expect(rateLimited.message).not.toContain('RAW SECRET')
    expect(rateLimited.message).not.toContain('192.168.1.9')

    const stringDetail = parseApiErrorEnvelope(
      500,
      { detail: 'postgres://admin:supersecret@db:5432/app failed' },
      null,
    )
    expect(stringDetail.code).toBeNull()
    expect(stringDetail.kind).toBe('server_error')
    expect(stringDetail.message).not.toContain('supersecret')
    expect(stringDetail.message).not.toContain('postgres://')

    const wrongPwd = parseApiErrorEnvelope(401, {
      detail: { code: 'invalid_credentials', error: 'wrong password' },
    })
    const expiredSess = parseApiErrorEnvelope(401, {
      detail: { code: 'unauthorized', error: 'session expired' },
    })
    expect(wrongPwd.kind).toBe('invalid_credentials')
    expect(expiredSess.kind).toBe('unauthorized')

    const setupReq = parseApiErrorEnvelope(503, {
      detail: { code: 'setup_required', error: 'not installed' },
    })
    const maint = parseApiErrorEnvelope(503, {
      detail: { code: 'maintenance_mode', reason: 'restore lock' },
    })
    expect(setupReq.kind).toBe('setup_required')
    expect(maint.kind).toBe('maintenance')
    expect(maint.message).not.toContain('restore lock')

    const emptyBody = parseApiErrorEnvelope(503, null, null)
    expect(emptyBody.kind).toBe('unavailable')
  })
})

describe('CLI check-api-contract.mjs drift & tampering negative tests (isolated temp copies)', () => {
  it('succeeds with exit code 0 on real contract files and leaves worktree untouched', () => {
    const beforeSpec = readFileSync(SPEC_PATH)
    const beforePending = readFileSync(PENDING_PATH)
    const beforeSchema = readFileSync(SCHEMA_PATH)

    const res = runCheckCli({
      specPath: SPEC_PATH,
      pendingPath: PENDING_PATH,
      schemaPath: SCHEMA_PATH,
    })

    expect(res.status).toBe(0)
    expect(res.stdout).toContain('[api:check] OK')
    expect(Buffer.compare(beforeSpec, readFileSync(SPEC_PATH))).toBe(0)
    expect(Buffer.compare(beforePending, readFileSync(PENDING_PATH))).toBe(0)
    expect(Buffer.compare(beforeSchema, readFileSync(SCHEMA_PATH))).toBe(0)
  })

  it('fails non-zero when an operation is deleted from admin.json', () => {
    const copy = createTempContractCopy()
    const spec = JSON.parse(readFileSync(copy.specPath, 'utf8')) as {
      paths: Record<string, Record<string, unknown>>
    }
    delete spec.paths['/api/logs']?.head
    writeFileSync(copy.specPath, JSON.stringify(spec, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('HEAD /api/logs')
  })

  it('fails non-zero when a fabricated operation is added to admin.json', () => {
    const copy = createTempContractCopy()
    const spec = JSON.parse(readFileSync(copy.specPath, 'utf8')) as {
      paths: Record<string, Record<string, unknown>>
    }
    spec.paths['/api/fabricated'] = {
      get: {
        operationId: 'getApiFabricated',
        responses: { '200': { description: 'fake' } },
      },
    }
    writeFileSync(copy.specPath, JSON.stringify(spec, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('/api/fabricated')
  })

  it('fails non-zero when admin.json and pending.json overlap', () => {
    const copy = createTempContractCopy()
    const pending = JSON.parse(readFileSync(copy.pendingPath, 'utf8')) as {
      pending: Array<{ method: string; path: string; phase: string }>
    }
    pending.pending.push({ method: 'GET', path: '/api/logs', phase: 'F5' })
    writeFileSync(copy.pendingPath, JSON.stringify(pending, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('GET /api/logs')
  })

  it('fails non-zero when a covered F1 operation regresses back to pending.json', () => {
    const copy = createTempContractCopy()
    const spec = JSON.parse(readFileSync(copy.specPath, 'utf8')) as {
      paths: Record<string, Record<string, unknown>>
    }
    const pending = JSON.parse(readFileSync(copy.pendingPath, 'utf8')) as {
      covered_operations_count: number
      pending_operations_count: number
      pending: Array<{ method: string; path: string; phase: string }>
    }
    delete spec.paths['/api/account-groups']?.get
    pending.covered_operations_count -= 1
    pending.pending_operations_count += 1
    pending.pending.push({
      method: 'GET',
      path: '/api/account-groups',
      phase: 'F5',
    })
    writeFileSync(copy.specPath, JSON.stringify(spec, null, 2), 'utf8')
    writeFileSync(copy.pendingPath, JSON.stringify(pending, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('regression forbidden')
  })

  it('fails non-zero when a covered F2 operation regresses back to pending.json', () => {
    const copy = createTempContractCopy()
    const spec = JSON.parse(readFileSync(copy.specPath, 'utf8')) as {
      paths: Record<string, Record<string, unknown>>
    }
    const pending = JSON.parse(readFileSync(copy.pendingPath, 'utf8')) as {
      covered_operations_count: number
      pending_operations_count: number
      pending: Array<{ method: string; path: string; phase: string }>
    }
    delete spec.paths['/api/overview/stats']?.get
    pending.covered_operations_count -= 1
    pending.pending_operations_count += 1
    pending.pending.push({
      method: 'GET',
      path: '/api/overview/stats',
      phase: 'F5',
    })
    writeFileSync(copy.specPath, JSON.stringify(spec, null, 2), 'utf8')
    writeFileSync(copy.pendingPath, JSON.stringify(pending, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('Covered F2 operation missing from admin.json (regression forbidden)')
  })

  it('fails non-zero when a covered F3 operation regresses back to pending.json', () => {
    const copy = createTempContractCopy()
    const spec = JSON.parse(readFileSync(copy.specPath, 'utf8')) as {
      paths: Record<string, Record<string, unknown>>
    }
    const pending = JSON.parse(readFileSync(copy.pendingPath, 'utf8')) as {
      covered_operations_count: number
      pending_operations_count: number
      pending: Array<{ method: string; path: string; phase: string }>
    }
    delete spec.paths['/api/keys']?.get
    pending.covered_operations_count -= 1
    pending.pending_operations_count += 1
    pending.pending.push({
      method: 'GET',
      path: '/api/keys',
      phase: 'F5',
    })
    writeFileSync(copy.specPath, JSON.stringify(spec, null, 2), 'utf8')
    writeFileSync(copy.pendingPath, JSON.stringify(pending, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('Covered F3 operation missing from admin.json (regression forbidden)')
  })

  it('fails non-zero when a covered F4 operation regresses back to pending.json (regress_f4)', () => {
    const copy = createTempContractCopy()
    const spec = JSON.parse(readFileSync(copy.specPath, 'utf8')) as {
      paths: Record<string, Record<string, unknown>>
    }
    const pending = JSON.parse(readFileSync(copy.pendingPath, 'utf8')) as {
      covered_operations_count: number
      pending_operations_count: number
      pending: Array<{ method: string; path: string; phase: string }>
    }
    delete spec.paths['/api/image-tasks']?.get
    pending.covered_operations_count -= 1
    pending.pending_operations_count += 1
    pending.pending.push({
      method: 'GET',
      path: '/api/image-tasks',
      phase: 'F5',
    })
    writeFileSync(copy.specPath, JSON.stringify(spec, null, 2), 'utf8')
    writeFileSync(copy.pendingPath, JSON.stringify(pending, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('Covered F4 operation missing from admin.json (regression forbidden)')
  })

  it('fails non-zero when a covered C02 operation regresses back to pending.json (regress_c02)', () => {
    const copy = createTempContractCopy()
    const spec = JSON.parse(readFileSync(copy.specPath, 'utf8')) as {
      paths: Record<string, Record<string, unknown>>
    }
    const pending = JSON.parse(readFileSync(copy.pendingPath, 'utf8')) as {
      covered_operations_count: number
      pending_operations_count: number
      pending: Array<{ method: string; path: string; phase: string }>
    }
    delete spec.paths['/api/account-jobs']?.post
    if (Object.keys(spec.paths['/api/account-jobs'] ?? {}).length === 0) {
      delete spec.paths['/api/account-jobs']
    }
    pending.covered_operations_count -= 1
    pending.pending_operations_count += 1
    pending.pending.push({
      method: 'POST',
      path: '/api/account-jobs',
      phase: 'F5',
    })
    writeFileSync(copy.specPath, JSON.stringify(spec, null, 2), 'utf8')
    writeFileSync(copy.pendingPath, JSON.stringify(pending, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('Covered C02 operation missing from admin.json (regression forbidden)')
  })

  it('fails non-zero when a covered C07 operation regresses back to pending.json (regress_c07)', () => {
    const copy = createTempContractCopy()
    const spec = JSON.parse(readFileSync(copy.specPath, 'utf8')) as {
      paths: Record<string, Record<string, unknown>>
    }
    const pending = JSON.parse(readFileSync(copy.pendingPath, 'utf8')) as {
      covered_operations_count: number
      pending_operations_count: number
      pending: Array<{ method: string; path: string; phase: string }>
    }
    delete spec.paths['/api/backups']?.get
    pending.covered_operations_count -= 1
    pending.pending_operations_count += 1
    pending.pending.push({
      method: 'GET',
      path: '/api/backups',
      phase: 'F5',
    })
    writeFileSync(copy.specPath, JSON.stringify(spec, null, 2), 'utf8')
    writeFileSync(copy.pendingPath, JSON.stringify(pending, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain(
      'Covered C07 operation missing from admin.json (regression forbidden)',
    )
  })

  it('fails non-zero when pending.json still contains a disallowed F2 phase entry', () => {
    const copy = createTempContractCopy()
    const pending = JSON.parse(readFileSync(copy.pendingPath, 'utf8')) as {
      pending: Array<{ method: string; path: string; phase: string }>
    }
    pending.pending.push({ method: 'GET', path: '/api/legacy-probe', phase: 'F2' })
    writeFileSync(copy.pendingPath, JSON.stringify(pending, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('must declare phase in F5')
  })

  it('fails non-zero when pending.json still contains a disallowed F3 phase entry', () => {
    const copy = createTempContractCopy()
    const pending = JSON.parse(readFileSync(copy.pendingPath, 'utf8')) as {
      pending: Array<{ method: string; path: string; phase: string }>
    }
    pending.pending.push({ method: 'GET', path: '/api/legacy-probe', phase: 'F3' })
    writeFileSync(copy.pendingPath, JSON.stringify(pending, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('must declare phase in F5')
  })

  it('fails non-zero when pending.json still contains a disallowed F4 phase entry (pending_with_f4)', () => {
    const copy = createTempContractCopy()
    const pending = JSON.parse(readFileSync(copy.pendingPath, 'utf8')) as {
      pending: Array<{ method: string; path: string; phase: string }>
    }
    pending.pending.push({ method: 'GET', path: '/api/legacy-probe', phase: 'F4' })
    writeFileSync(copy.pendingPath, JSON.stringify(pending, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('must declare phase in F5')
  })

  it('fails non-zero when a HEAD operation declares response content', () => {
    const copy = createTempContractCopy()
    const spec = JSON.parse(readFileSync(copy.specPath, 'utf8')) as {
      paths: Record<string, Record<string, { responses: Record<string, unknown> }>>
    }
    spec.paths['/auth/status']!.head!.responses['200'] = {
      description: 'Illegal body on HEAD',
      content: {
        'application/json': {
          schema: { type: 'object' },
        },
      },
    }
    writeFileSync(copy.specPath, JSON.stringify(spec, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('must NOT declare "content"')
  })

  it('fails non-zero when admin.json contains an external $ref', () => {
    const copy = createTempContractCopy()
    const spec = JSON.parse(readFileSync(copy.specPath, 'utf8')) as {
      components: { schemas: Record<string, unknown> }
    }
    spec.components.schemas.OkResponse = {
      $ref: 'https://example.com/spec.json#/components/schemas/OkResponse',
    }
    writeFileSync(copy.specPath, JSON.stringify(spec, null, 2), 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('External or non-local $ref is forbidden')
  })

  it('fails non-zero when schema.d.ts is stale and refuses to overwrite it', () => {
    const copy = createTempContractCopy()
    const staleContent = `${readFileSync(copy.schemaPath, 'utf8')}\n// stale drift\n`
    writeFileSync(copy.schemaPath, staleContent, 'utf8')

    const res = runCheckCli(copy)
    expect(res.status).not.toBe(0)
    expect(res.stderr).toContain('out of date')
    // 确认只读检查未覆写磁盘文件
    expect(readFileSync(copy.schemaPath, 'utf8')).toBe(staleContent)
  })

  it('fails non-zero when schema.d.ts contains CRLF line endings or UTF-8 BOM', () => {
    const copyCrlf = createTempContractCopy()
    const lfText = readFileSync(copyCrlf.schemaPath, 'utf8')
    const crlfText = lfText.replace(/\n/g, '\r\n')
    writeFileSync(copyCrlf.schemaPath, crlfText, 'utf8')

    const resCrlf = runCheckCli(copyCrlf)
    expect(resCrlf.status).not.toBe(0)
    expect(resCrlf.stderr).toContain('CRLF')
    expect(readFileSync(copyCrlf.schemaPath, 'utf8')).toBe(crlfText)

    const copyBom = createTempContractCopy()
    const bomBuf = Buffer.concat([
      Buffer.from([0xef, 0xbb, 0xbf]),
      readFileSync(copyBom.schemaPath),
    ])
    writeFileSync(copyBom.schemaPath, bomBuf)

    const resBom = runCheckCli(copyBom)
    expect(resBom.status).not.toBe(0)
    expect(resBom.stderr).toContain('BOM')
  })

  it('blocks Authorization/Cookie headers, __Host- cookies and 2-part truncated JWTs, and preserves null daily_image_count', () => {
    for (const candidate of [
      'Authorization: Bearer sk-1234567890',
      'authorization: Basic dXNlcjpwYXNz',
      'Cookie: sid=abc123456',
      '__Host-next-auth.csrf-token=abc123',
      'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTYifQ',
    ]) {
      expect(looksLikeCredentialString(candidate)).toBe(true)
    }
    expect(looksLikeCredentialString('prod-group-01')).toBe(false)
    expect(looksLikeCredentialString('ops@example.com')).toBe(false)

    const projected = projectAccountsListResponse({
      items: [
        {
          id: 'token:no-daily-01',
          email: 'ops@example.com',
          source_type: 'vivify',
          channel_id: 'vivify',
          effective_status: 'normal',
          reason_code: 'normal',
          remaining_credits: 50,
          daily_image_count: null,
        },
        {
          id: 'token:omit-daily-02',
          email: 'ops2@example.com',
          source_type: 'igly',
          channel_id: 'igly',
          effective_status: 'normal',
          reason_code: 'normal',
          remaining_credits: 60,
        },
      ],
      total: 2,
      all_total: 2,
      page: 1,
      page_size: 20,
      as_of: '2026-12-29T10:00:00Z',
    })
    expect(projected.items[0]?.dailyImageCount).toBeNull()
    expect(projected.items[1]?.dailyImageCount).toBeNull()
  })
})

describe('Monitor realtime dashboard & detail breakdown OpenAPI + Zod contract', () => {
  function buildBaseMonitorRealtimeWire() {
    return {
      updated_at: '2026-12-31T10:00:00Z',
      capabilities: {
        active_tracking: true,
        duration_tracking: true,
        stage_events: true,
        p95_latency: true,
        slow_threshold_ms: 15000,
      },
      window: {
        completed: 1,
        completed_capacity: 1000,
        active: 1,
        active_capacity: 200,
        active_truncated: false,
        events: 1,
        events_capacity: 200,
      },
      summary: {
        active: 1,
        completed: 1,
        total: 1,
        success: 1,
        failed: 0,
        rate_limited: 0,
        unknown: 0,
        success_rate: 100,
        avg_duration_ms: 1850,
        p95_duration_ms: 1850,
        duration_sample_count: 1,
        slow_count: 0,
        very_slow_count: 0,
        by_channel: { chatgpt: 1 },
        by_operation: { generate: 1 },
        by_status: { '200': 1 },
        by_endpoint: { '/v1/images/generations': 1 },
        by_model: { 'gpt-image-2.6': 1 },
      },
      active: [
        {
          call_id: 'call-active-1',
          trace_id: 'trace-active-1',
          request_id: 'req-active-1',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          channel_id: 'chatgpt',
          line_id: 'codex',
          active: true,
          elapsed_ms: 4200,
          current_stage: 'upstream_execute',
          stages: [
            {
              at: '2026-12-31T09:59:56Z',
              call_id: 'call-active-1',
              channel_id: 'chatgpt',
              line_id: 'codex',
              stage: 'ingress',
              status: 'ok',
              elapsed_ms: 12,
            },
          ],
        },
      ],
      recent: [
        {
          call_id: 'call-done-1',
          trace_id: 'trace-done-1',
          request_id: 'req-done-1',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          channel_id: 'chatgpt',
          line_id: 'web',
          status: 200,
          duration_ms: 1850,
          access_token: 'eyJhbGciOiJIUzI1NiJ9.should-be-stripped.sig',
        },
      ],
      slow: [],
      events: [
        {
          at: '2026-12-31T09:59:56Z',
          call_id: 'call-active-1',
          trace_id: 'trace-active-1',
          channel_id: 'chatgpt',
          line_id: 'codex',
          model: 'gpt-image-2.6',
          stage: 'upstream_execute',
          status: 'started',
          elapsed_ms: 210,
        },
      ],
      total: 1,
      limit: 100,
      offset: 0,
    }
  }

  function buildDashboardWire() {
    return {
      epoch: 'ep-20261231-01',
      as_of: '2026-12-31T10:00:00Z',
      as_of_unix: 1798711200,
      range_seconds: 300,
      window_seconds: 60,
      coverage_seconds: 60,
      complete: true,
      clock_reset: false,
      totals: {
        starts: 120,
        rps: 2,
        active: 3,
        completed: 118,
        success: 110,
        failed: 5,
        rate_limited: 3,
        timeout: 2,
        unknown: 0,
        exceptions: 8,
        success_rate: 93.2,
        avg_duration_ms: 2450.5,
        p95_duration_ms: 6400,
        p95_approx: true,
        p95_lower_ms: 6048,
        p95_overflow: false,
        p95_degraded: false,
        duration_sample_count: 118,
        slow_count: 2,
        very_slow_count: 0,
      },
      lines: [
        {
          key: 'chatgpt:web',
          channel_id: 'chatgpt',
          line_id: 'web',
          label: 'ChatGPT Web',
          active: 1,
          assigned: 50,
          completed: 49,
          success: 47,
          failed: 1,
          rate_limited: 1,
          timeout: 1,
          unknown: 0,
          exceptions: 2,
          success_rate: 95.9,
          avg_duration_ms: 2100,
          p95_duration_ms: 5120,
          p95_approx: true,
          p95_lower_ms: 4864,
          p95_overflow: false,
          p95_degraded: false,
          duration_sample_count: 49,
        },
        {
          key: 'chatgpt:codex',
          channel_id: 'chatgpt',
          line_id: 'codex',
          label: 'ChatGPT Codex',
          active: 2,
          assigned: 40,
          completed: 39,
          success: 35,
          failed: 3,
          rate_limited: 1,
          timeout: 1,
          unknown: 0,
          exceptions: 4,
          success_rate: 89.7,
          avg_duration_ms: 3100,
          p95_duration_ms: null,
          p95_approx: true,
          p95_lower_ms: 600000,
          p95_overflow: true,
          p95_degraded: false,
          duration_sample_count: 39,
        },
        {
          key: 'vivify:vivify',
          channel_id: 'vivify',
          line_id: 'vivify',
          label: 'Vivify',
          active: 0,
          assigned: 20,
          completed: 20,
          success: 19,
          failed: 0,
          rate_limited: 1,
          timeout: 0,
          unknown: 0,
          exceptions: 1,
          success_rate: 95,
          avg_duration_ms: 1900,
          p95_duration_ms: 3600,
          p95_approx: true,
          p95_lower_ms: 3400,
          p95_overflow: false,
          p95_degraded: false,
          duration_sample_count: 20,
        },
        {
          key: 'igly:igly',
          channel_id: 'igly',
          line_id: 'igly',
          label: 'igly',
          active: 0,
          assigned: 0,
          completed: 0,
          success: 0,
          failed: 0,
          rate_limited: 0,
          timeout: 0,
          unknown: 0,
          exceptions: 0,
          success_rate: null,
          avg_duration_ms: null,
          p95_duration_ms: null,
          p95_approx: true,
          p95_lower_ms: null,
          p95_overflow: false,
          p95_degraded: false,
          duration_sample_count: 0,
        },
      ],
      unassigned: {
        active: 0,
        completed: 10,
        success: 9,
        failed: 1,
        rate_limited: 0,
        timeout: 0,
        unknown: 0,
        exceptions: 1,
      },
      series: [
        {
          at: '2026-12-31T09:55:00Z',
          at_unix: 1798710900,
          covered: false,
          rpm: null,
          active: null,
          p95_duration_ms: null,
          p95_overflow: false,
          p95_degraded: false,
          failed_5s: 0,
          rate_limited_5s: 0,
        },
        {
          at: '2026-12-31T10:00:00Z',
          at_unix: 1798711200,
          covered: true,
          rpm: 120,
          active: 3,
          p95_duration_ms: 6400,
          p95_overflow: false,
          p95_degraded: false,
          failed_5s: 1,
          rate_limited_5s: 2,
        },
      ],
      detail_scope: {
        active_returned: 1,
        active_total: 3,
        active_capacity: 200,
        active_truncated: false,
        recent_returned: 1,
        recent_retained: 118,
        recent_capacity: 1000,
        exceptions_returned: 1,
        exceptions_retained: 8,
        exceptions_capacity: 50,
        exceptions_truncated: false,
        events_returned: 1,
        events_retained: 40,
        events_capacity: 200,
      },
      exceptions: [
        {
          call_id: 'call-timeout-1',
          trace_id: 'trace-timeout-1',
          request_id: 'req-timeout-1',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          channel_id: 'chatgpt',
          line_id: 'codex',
          status: 504,
          duration_ms: 120500,
          reason_code: 'timeout',
          error: 'upstream timeout Authorization: Bearer sk-secret1234567890',
        },
      ],
    }
  }

  it('declares optional monitor dashboard params & closed schemas in admin.json without altering legacy stage enums or route counts', () => {
    const spec = JSON.parse(readFileSync(SPEC_PATH, 'utf8')) as {
      paths: Record<
        string,
        Record<
          string,
          {
            parameters?: Array<{ $ref?: string }>
            responses?: Record<string, Record<string, unknown>>
          }
        >
      >
      components: {
        parameters: Record<
          string,
          {
            name: string
            in: string
            required?: boolean
            schema?: { type?: string; enum?: unknown[] }
          }
        >
        schemas: Record<
          string,
          {
            enum?: unknown[]
            additionalProperties?: boolean
            required?: string[]
            properties?: Record<string, Record<string, unknown>>
          }
        >
      }
    }

    // 参数定义与挂载校验
    expect(spec.components.parameters.MonitorViewParam).toMatchObject({
      name: 'view',
      in: 'query',
      required: false,
      schema: { type: 'string', enum: ['dashboard'] },
    })
    expect(spec.components.parameters.MonitorRangeSecondsParam).toMatchObject({
      name: 'range_seconds',
      in: 'query',
      required: false,
      schema: { type: 'integer', enum: [300, 900] },
    })

    for (const method of ['get', 'head'] as const) {
      const realtimeRefs = (
        spec.paths['/api/monitor/realtime']?.[method]?.parameters ?? []
      ).map((p) => p.$ref)
      expect(realtimeRefs).toContain('#/components/parameters/MonitorViewParam')
      expect(realtimeRefs).toContain(
        '#/components/parameters/MonitorRangeSecondsParam',
      )

      const detailRefs = (
        spec.paths['/api/monitor/realtime/{call_id}']?.[method]?.parameters ?? []
      ).map((p) => p.$ref)
      expect(detailRefs).toContain('#/components/parameters/MonitorViewParam')
    }

    // 严禁放宽旧 5 阶段 / 4 状态枚举
    expect(spec.components.schemas.MonitorStageName?.enum).toEqual([
      'ingress',
      'account_select',
      'proxy_resolve',
      'upstream_execute',
      'result_save',
    ])
    expect(spec.components.schemas.MonitorStageStatus?.enum).toEqual([
      'started',
      'ok',
      'failed',
      'skipped',
    ])
    expect(spec.components.schemas.MonitorLineId?.enum).toEqual([
      'web',
      'codex',
      'vivify',
      'igly',
    ])
    expect(spec.components.schemas.MonitorReasonCode?.enum).toEqual(['timeout'])
    expect(spec.components.schemas.MonitorStageSpanStatus?.enum).toEqual([
      'started',
      'ok',
      'failed',
      'skipped',
      'unknown',
    ])

    // 全部新增字段均保持可选、封闭 additionalProperties: false
    expect(spec.components.schemas.MonitorStageEvent?.properties).toHaveProperty(
      'line_id',
    )
    expect(spec.components.schemas.MonitorStageEvent?.required).toEqual([
      'call_id',
      'stage',
      'at',
    ])
    for (const field of ['line_id', 'elapsed_ms', 'reason_code']) {
      expect(spec.components.schemas.MonitorCallInfo?.properties).toHaveProperty(
        field,
      )
      expect(spec.components.schemas.MonitorCallInfo?.required).not.toContain(
        field,
      )
    }
    expect(
      spec.components.schemas.MonitorRealtimeResponse?.properties,
    ).toHaveProperty('dashboard')
    expect(
      spec.components.schemas.MonitorRealtimeResponse?.required,
    ).not.toContain('dashboard')
    expect(
      spec.components.schemas.MonitorRealtimeDetailResponse?.required,
    ).toEqual(['detail'])
    for (const field of ['epoch', 'as_of', 'stage_breakdown']) {
      expect(
        spec.components.schemas.MonitorRealtimeDetailResponse?.properties,
      ).toHaveProperty(field)
    }

    for (const closedName of [
      'MonitorDashboardTotals',
      'MonitorDashboardLine',
      'MonitorDashboardUnassigned',
      'MonitorDashboardSeriesPoint',
      'MonitorDashboardDetailScope',
      'MonitorRealtimeDashboard',
      'MonitorStageSpan',
    ]) {
      expect(spec.components.schemas[closedName]?.additionalProperties).toBe(
        false,
      )
    }
    expect(spec.components.schemas.MonitorStageSpan?.required).toEqual([
      'stage',
      'status',
      'in_progress',
      'truncated',
    ])
  })

  it('parses legacy monitor snapshot without dashboard and strips unknown fields', () => {
    const snap = parseMonitorRealtimeResponse(
      buildBaseMonitorRealtimeWire(),
      '2026-12-31T10:00:01Z',
    )
    expect(snap.dashboard).toBeUndefined()
    expect(snap.active[0]?.lineId).toBe('codex')
    expect(snap.active[0]?.elapsedMs).toBe(4200)
    expect(snap.events[0]?.lineId).toBe('codex')
    expect(snap.recent[0]?.lineId).toBe('web')
    expect('access_token' in (snap.recent[0] as unknown as Record<string, unknown>)).toBe(false)
  })

  it('parses dashboard monitor snapshot, sanitizes exception errors, and rejects malformed payloads', () => {
    const snap = parseMonitorRealtimeResponse({
      ...buildBaseMonitorRealtimeWire(),
      dashboard: buildDashboardWire(),
    })

    expect(snap.dashboard).toBeDefined()
    expect(snap.dashboard?.epoch).toBe('ep-20261231-01')
    expect(snap.dashboard?.rangeSeconds).toBe(300)
    expect(snap.dashboard?.coverageSeconds).toBe(60)
    expect(snap.dashboard?.totals.p95LowerMs).toBe(6048)
    expect(snap.dashboard?.totals.rateLimited).toBe(3)
    expect(snap.dashboard?.lines).toHaveLength(4)
    expect(snap.dashboard?.lines[1]?.p95Overflow).toBe(true)
    expect(snap.dashboard?.lines[1]?.p95DurationMs).toBeNull()
    expect(snap.dashboard?.series[0]?.covered).toBe(false)
    expect(snap.dashboard?.series[0]?.rpm).toBeNull()
    expect(snap.dashboard?.series[1]?.rateLimited5s).toBe(2)
    expect(snap.dashboard?.detailScope.exceptionsCapacity).toBe(50)
    expect(snap.dashboard?.exceptions[0]?.reasonCode).toBe('timeout')
    expect(snap.dashboard?.exceptions[0]?.error).not.toContain('sk-secret1234567890')

    // 严禁放宽旧 stage status 枚举（MonitorStageEvent 不允许 unknown）
    const badStageEvent = buildBaseMonitorRealtimeWire()
    badStageEvent.events[0] = {
      ...badStageEvent.events[0]!,
      status: 'unknown' as never,
    }
    expect(() => parseMonitorRealtimeResponse(badStageEvent)).toThrow()

    // 畸形 dashboard 必须抛错，绝不静默伪造空闲
    const invalidDashboards: unknown[] = [
      null,
      'corrupted',
      { ...buildDashboardWire(), range_seconds: 600 },
      { ...buildDashboardWire(), coverage_seconds: 61 },
      { ...buildDashboardWire(), window_seconds: 30, coverage_seconds: 40 },
      {
        ...buildDashboardWire(),
        lines: [
          {
            ...buildDashboardWire().lines[0]!,
            key: 'chatgpt:codex',
            line_id: 'web',
          },
        ],
      },
      {
        ...buildDashboardWire(),
        lines: [buildDashboardWire().lines[0]!, buildDashboardWire().lines[0]!],
      },
      {
        ...buildDashboardWire(),
        totals: { ...buildDashboardWire().totals, starts: -1 },
      },
      {
        ...buildDashboardWire(),
        exceptions: [
          {
            ...buildDashboardWire().exceptions[0]!,
            reason_code: 'not_allowed',
          },
        ],
      },
    ]

    for (const badDashboard of invalidDashboards) {
      expect(() =>
        parseMonitorRealtimeResponse({
          ...buildBaseMonitorRealtimeWire(),
          dashboard: badDashboard,
        }),
      ).toThrow()
    }
  })

  it('parses legacy & dashboard detail responses including stage_breakdown and rejects malformed spans', () => {
    const legacyRaw = {
      detail: {
        call_id: 'call-1',
        trace_id: 'trace-1',
        request_id: 'req-1',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
      },
    }
    expect(parseMonitorRealtimeDetailResponse(legacyRaw).callId).toBe('call-1')
    expect(parseMonitorRealtimeDetailWithMetaResponse(legacyRaw)).toEqual({
      detail: {
        callId: 'call-1',
        traceId: 'trace-1',
        requestId: 'req-1',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
      },
    })

    const withMetaRaw = {
      detail: {
        ...legacyRaw.detail,
        channel_id: 'chatgpt',
        line_id: 'codex',
        elapsed_ms: 9100,
        reason_code: 'timeout',
      },
      epoch: 'ep-20261231-01',
      as_of: '2026-12-31T10:00:00Z',
      stage_breakdown: [
        {
          stage: 'ingress',
          status: 'ok',
          started_at: '2026-12-31T09:59:50Z',
          ended_at: '2026-12-31T09:59:50.020Z',
          start_elapsed_ms: 0,
          end_elapsed_ms: 20,
          duration_ms: 20,
          in_progress: false,
          truncated: false,
        },
        {
          stage: 'upstream_execute',
          status: 'unknown',
          duration_ms: null,
          in_progress: true,
          truncated: true,
        },
        {
          stage: 'result_save',
          status: 'skipped',
          in_progress: false,
          truncated: false,
        },
      ],
    }

    const parsedMeta = parseMonitorRealtimeDetailWithMetaResponse(withMetaRaw)
    expect(parsedMeta.epoch).toBe('ep-20261231-01')
    expect(parsedMeta.asOf).toBe('2026-12-31T10:00:00Z')
    expect(parsedMeta.detail.lineId).toBe('codex')
    expect(parsedMeta.detail.elapsedMs).toBe(9100)
    expect(parsedMeta.detail.reasonCode).toBe('timeout')
    expect(parsedMeta.stageBreakdown).toEqual([
      {
        stage: 'ingress',
        status: 'ok',
        startedAt: '2026-12-31T09:59:50Z',
        endedAt: '2026-12-31T09:59:50.020Z',
        startElapsedMs: 0,
        endElapsedMs: 20,
        durationMs: 20,
        inProgress: false,
        truncated: false,
      },
      {
        stage: 'upstream_execute',
        status: 'unknown',
        durationMs: null,
        inProgress: true,
        truncated: true,
      },
      {
        stage: 'result_save',
        status: 'skipped',
        durationMs: null,
        inProgress: false,
        truncated: false,
      },
    ])

    // 畸形 stage_breakdown 必须报错
    expect(() =>
      parseMonitorRealtimeDetailWithMetaResponse({
        ...withMetaRaw,
        stage_breakdown: [
          {
            stage: 'invalid_stage',
            status: 'ok',
            in_progress: false,
            truncated: false,
          },
        ],
      }),
    ).toThrow()
    expect(() =>
      parseMonitorRealtimeDetailWithMetaResponse({
        ...withMetaRaw,
        stage_breakdown: [
          {
            stage: 'ingress',
            status: 'ok',
            duration_ms: -5,
            in_progress: false,
            truncated: false,
          },
        ],
      }),
    ).toThrow()
  })
})

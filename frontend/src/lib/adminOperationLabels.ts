import type {
  AdminOperationActorType,
  AdminOperationHeader,
  AdminOperationItemStatus,
  AdminOperationStatus,
} from '@/contracts/console'

/**
 * 全站管理操作与审计记录统一中文映射表（供 C02 账号批次、共享抽屉与 C03 任务日志共用）。
 * 纯函数实现，零副作用、零业务特征依赖。
 */

export const TASK_LOGS_MODULE_OPTIONS = [
  { value: 'accounts', label: '账号', keywords: ['account', 'pool', 'group', '号池', '分组'] },
  { value: 'keys', label: 'API 密钥', keywords: ['api_key', 'token', '密钥', '令牌'] },
  { value: 'proxy', label: '代理', keywords: ['egress', 'node', 'profile', '节点', '出口'] },
  { value: 'gallery', label: '图片', keywords: ['images', 'tag', 'media', '图库', '标签'] },
  { value: 'storage', label: '存储', keywords: ['webdav', 'sync', 'retention', '同步', '核验'] },
  { value: 'settings', label: '系统设置', keywords: ['config', 'channel', '配置', '渠道'] },
  { value: 'security', label: '安全', keywords: ['ip', 'policy', 'acl', '访问控制', '策略'] },
  { value: 'backups', label: '备份', keywords: ['backup', 'restore', 'archive', '恢复', '归档'] },
  { value: 'diagnostics', label: '诊断', keywords: ['debug', 'pending', 'resolve', '单图', '裁决'] },
  { value: 'logs', label: '日志', keywords: ['call', 'cleanup', '调用日志', '清理'] },
  { value: 'auth', label: '认证', keywords: ['login', 'logout', 'password', 'session', '登录', '密码'] },
] as const

export const ALLOWED_TASK_LOGS_MODULES = [
  'accounts',
  'keys',
  'proxy',
  'gallery',
  'storage',
  'settings',
  'security',
  'backups',
  'diagnostics',
  'logs',
  'auth',
] as const

export type TaskLogsCanonicalModule = (typeof ALLOWED_TASK_LOGS_MODULES)[number]
export type TaskLogsModuleFilter = 'all' | TaskLogsCanonicalModule

const TASK_LOGS_MODULE_ALIAS_MAP: Readonly<
  Record<string, TaskLogsCanonicalModule>
> = {
  images: 'gallery',
  backup: 'backups',
}

/**
 * 规范化任务日志模块筛选值：
 * - 将历史别名 `images` → `gallery`、`backup` → `backups` 归一为后端识别的规范模块名；
 * - 其余仅放行 `ALLOWED_TASK_LOGS_MODULES` 白名单（与下拉选项 100% 一致）。
 */
export function normalizeTaskLogsModuleValue(
  raw: string,
): { canonical: TaskLogsCanonicalModule; aliased: boolean } | null {
  const lower = raw.trim().toLowerCase()
  if (!lower) return null
  const aliased = TASK_LOGS_MODULE_ALIAS_MAP[lower]
  if (aliased) {
    return { canonical: aliased, aliased: true }
  }
  if ((ALLOWED_TASK_LOGS_MODULES as readonly string[]).includes(lower)) {
    return { canonical: lower as TaskLogsCanonicalModule, aliased: false }
  }
  return null
}

export const TASK_LOGS_STATUS_FILTER_VALUES = [
  'active',
  'queued',
  'running',
  'cancel_requested',
  'succeeded',
  'partial',
  'failed',
  'cancelled',
  'interrupted',
  'rejected',
  'uncertain',
] as const

export type TaskLogsStatusFilter =
  | 'all'
  | (typeof TASK_LOGS_STATUS_FILTER_VALUES)[number]

export const TASK_LOGS_ACTOR_FILTER_VALUES = [
  'admin',
  'unauthenticated_security',
] as const

export type TaskLogsActorFilter = 'all' | AdminOperationActorType

export function formatAdminModuleLabel(moduleName: string): string {
  switch (moduleName.trim().toLowerCase()) {
    case 'accounts':
    case 'account':
    case 'account_groups':
      return '账号'
    case 'keys':
    case 'api_keys':
    case 'key':
      return 'API 密钥'
    case 'proxy':
    case 'proxies':
      return '代理'
    case 'images':
    case 'image':
    case 'gallery':
    case 'media':
      return '图片'
    case 'storage':
      return '存储'
    case 'settings':
    case 'system':
      return '系统设置'
    case 'security':
      return '安全'
    case 'backups':
    case 'backup':
      return '备份'
    case 'diagnostics':
    case 'diagnostic':
    case 'debug':
      return '诊断'
    case 'logs':
    case 'log':
      return '日志'
    case 'auth':
      return '认证'
    default:
      return moduleName.trim() || '系统'
  }
}

export function formatAdminActorTypeLabel(
  actorType: AdminOperationActorType | string,
): string {
  switch (actorType.trim().toLowerCase()) {
    case 'unauthenticated_security':
      return '未认证安全事件'
    case 'admin':
      return '管理员'
    default:
      return actorType.trim() || '管理员'
  }
}

export function formatAdminTargetTypeLabel(targetType: string): string {
  switch (targetType.trim().toLowerCase()) {
    case 'account':
      return '账号'
    case 'account_batch':
      return '账号批次'
    case 'account_group':
      return '账号分组'
    case 'api_key':
    case 'key':
      return 'API 密钥'
    case 'proxy_group':
      return '代理组'
    case 'proxy_profile':
      return '命名代理配置'
    case 'proxy_settings':
      return '代理出口设置'
    case 'proxy':
      return '代理节点'
    case 'image':
    case 'gallery_image':
      return '图库图片'
    case 'image_tag':
      return '图片标签'
    case 'storage_node':
      return '存储节点'
    case 'storage_sync':
    case 'storage_sync_batch':
      return '存储同步队列'
    case 'storage':
      return '图片存储'
    case 'settings':
    case 'config':
      return '系统配置'
    case 'ip_policy':
    case 'security_policy':
      return '全局访问控制'
    case 'backup':
    case 'backup_archive':
      return '备份归档'
    case 'backup_config':
      return '备份配置'
    case 'diagnostic_image':
      return '单图诊断'
    case 'pending_verification':
      return '待核验记录'
    case 'system_logs':
    case 'call_logs':
    case 'logs':
      return '调用日志'
    case 'admin_session':
    case 'admin_auth':
    case 'session':
      return '管理员会话'
    case 'system':
    case 'instance':
      return '系统实例'
    default:
      return targetType.trim() || '目标对象'
  }
}

/**
 * 格式化管理操作动作中文标签（支持按模块精细消歧，如 keys.create vs accounts.create）。
 */
export function formatAdminActionLabel(
  action: string,
  moduleName?: string,
): string {
  const act = action.trim().toLowerCase()
  const mod = (moduleName ?? '').trim().toLowerCase()

  // 按模块消歧的动作映射
  if (mod === 'keys' || mod === 'api_keys') {
    switch (act) {
      case 'create':
        return '新建密钥'
      case 'update':
        return '修改密钥'
      case 'rotate':
        return '轮换密钥'
      case 'enable':
        return '启用密钥'
      case 'disable':
        return '禁用密钥'
      case 'delete':
        return '删除密钥'
    }
  }

  if (mod === 'proxy' || mod === 'proxies') {
    switch (act) {
      case 'save_group':
      case 'create_group':
        return '保存代理组'
      case 'update_group':
        return '更新代理组'
      case 'delete_group':
        return '删除代理组'
      case 'save_profile':
      case 'create_profile':
        return '保存代理配置'
      case 'update_profile':
        return '更新代理配置'
      case 'delete_profile':
        return '删除代理配置'
      case 'update_settings':
      case 'update_egress':
      case 'update':
        return '更新出口设置'
      case 'test':
      case 'probe':
        return '检测代理连通性'
    }
  }

  if (mod === 'images' || mod === 'gallery' || mod === 'media') {
    switch (act) {
      case 'set_tags':
      case 'update_tags':
        return '维护图片标签'
      case 'delete_tag':
      case 'remove_tag':
      case 'delete_global_tag':
        return '全局移除标签'
      case 'retry_sync':
      case 'sync_retry':
        return '手动补传图片'
    }
  }

  if (mod === 'storage') {
    switch (act) {
      case 'update':
      case 'update_config':
      case 'update_nodes':
        return '更新存储配置'
      case 'test':
      case 'test_webdav':
      case 'webdav_test':
        return '测试 WebDAV 连接'
      case 'retry_sync':
      case 'sync_retry':
        return '手动重试同步'
      case 'reconcile':
        return '手动存储核验'
      case 'retention':
      case 'run_retention':
        return '执行保留策略清理'
    }
  }

  if (mod === 'settings' || mod === 'system') {
    switch (act) {
      case 'update':
      case 'patch':
      case 'save':
        return '更新系统配置'
      case 'update_channels':
        return '更新渠道参数'
      case 'update_image_errors':
        return '更新错误映射'
    }
  }

  if (mod === 'security') {
    switch (act) {
      case 'update':
      case 'update_ip_policy':
      case 'ip_policy_update':
        return '更新访问控制策略'
      case 'ip_blocked':
        return '拦截来源 IP'
    }
  }

  if (mod === 'backups' || mod === 'backup') {
    switch (act) {
      case 'create':
        return '创建逻辑备份'
      case 'upload':
        return '上传备份归档'
      case 'inspect':
        return '预检备份归档'
      case 'download':
        return '下载备份归档'
      case 'restore':
        return '执行逻辑恢复'
      case 'update_config':
      case 'update':
        return '更新备份配置'
      case 'delete':
        return '删除备份归档'
    }
  }

  if (mod === 'diagnostics' || mod === 'debug') {
    switch (act) {
      case 'generate':
      case 'diagnose':
      case 'image_diagnose':
      case 'diagnose_image':
        return '单图诊断检测'
      case 'edit':
      case 'image_edit':
        return '单图编辑检测'
      case 'resolve':
      case 'resolve_pending':
        return '人工裁决待核验'
      case 'confirm_failed':
        return '裁决确认失败'
      case 'allow_retry':
        return '裁决允许重试'
    }
  }

  if (mod === 'logs') {
    switch (act) {
      case 'delete':
      case 'delete_logs':
      case 'cleanup':
        return '清理调用日志'
    }
  }

  if (mod === 'auth') {
    switch (act) {
      case 'login':
        return '管理员登录'
      case 'login_failed':
        return '登录认证失败'
      case 'login_rate_limited':
        return '登录频率受限'
      case 'logout':
        return '退出登录'
      case 'change_password':
        return '修改管理员密码'
      case 'setup':
        return '首次系统安装'
      case 'csrf_rejected':
        return 'CSRF 校验拒绝'
      case 'origin_rejected':
        return '请求来源拒绝'
      case 'unauthorized':
        return '未认证访问拦截'
      case 'ip_blocked':
        return 'IP 访问策略拦截'
    }
  }

  // 全局 / 账号与 C03 完整后端动作映射（100% 对齐 adminRouteAuditCatalog 与 C02）
  switch (act) {
    // C02 账号并行批次六项动作
    case 'probe':
      return '更新额度'
    case 'refresh':
      return '刷新凭据'
    case 'enable':
      return '启用账号'
    case 'disable':
      return '禁用账号'
    case 'group':
      return '调整分组'
    case 'delete':
      return '删除账号'
    // 账号与分组同步写操作
    case 'create':
    case 'add':
      return '添加账号'
    case 'import':
    case 'batch_import':
    case 'account_import':
      return '导入账号'
    case 'update':
    case 'account_update':
      return '修改账号'
    case 'account_batch_update':
      return '批量更新账号'
    case 'batch_delete':
    case 'account_delete':
      return '删除账号'
    case 'account_probe_legacy':
      return '探测账号额度'
    case 'account_refresh_legacy':
      return '刷新账号凭据'
    case 'clear_cooldown':
    case 'account_clear_cooldown':
      return '解除账号冷却'
    case 'assign_group':
    case 'account_group_bind':
      return '绑定账号分组'
    case 'create_group':
    case 'group_create':
      return '新建分组'
    case 'update_group':
    case 'group_update':
    case 'account_group_upsert':
      return '保存账号分组'
    case 'delete_group':
    case 'group_delete':
    case 'account_group_delete':
      return '删除账号分组'
    case 'legacy_task_submit':
      return '提交兼容任务'
    case 'legacy_task_cancel':
      return '取消兼容任务'
    // API 密钥
    case 'key_create':
      return '新建密钥'
    case 'key_update':
      return '修改密钥'
    case 'rotate':
    case 'key_rotate':
      return '轮换密钥'
    case 'key_delete':
      return '删除密钥'
    // 代理池
    case 'save_group':
    case 'proxy_group_upsert':
      return '保存代理组'
    case 'proxy_group_delete':
      return '删除代理组'
    case 'save_profile':
    case 'proxy_profile_upsert':
      return '保存代理配置'
    case 'delete_profile':
    case 'proxy_profile_delete':
      return '删除代理配置'
    case 'proxy_test':
      return '检测代理连通性'
    // 图片与存储
    case 'set_tags':
    case 'image_tags_set':
      return '维护图片标签'
    case 'delete_tag':
    case 'delete_global_tag':
    case 'image_tag_delete':
      return '全局移除标签'
    case 'test_webdav':
    case 'webdav_test':
      return '测试 WebDAV 连接'
    case 'storage_sync_history':
      return '手动补传历史图片'
    case 'retry_sync':
    case 'sync_retry':
    case 'storage_sync_retry':
      return '手动重试同步'
    case 'reconcile':
    case 'storage_reconcile':
      return '手动存储核验'
    case 'retention':
    case 'run_retention':
    case 'storage_retention_run':
      return '执行保留策略清理'
    // 系统设置与安全
    case 'settings_update':
      return '更新系统配置'
    case 'update_ip_policy':
    case 'ip_policy_update':
      return '更新访问控制策略'
    // 备份与恢复
    case 'backup_create':
      return '创建逻辑备份'
    case 'upload':
    case 'backup_upload':
      return '上传备份归档'
    case 'inspect':
    case 'backup_inspect':
      return '预检备份归档'
    case 'download':
    case 'backup_download':
      return '下载备份归档'
    case 'restore':
    case 'backup_restore':
      return '执行逻辑恢复'
    // 诊断与日志
    case 'diagnostic_image_run':
      return '单图诊断检测'
    case 'resolve_pending':
    case 'pending_verification_resolve':
      return '人工裁决待核验'
    case 'delete_logs':
    case 'call_logs_delete':
      return '清理调用日志'
    case 'usage_append':
      return '手工追加用量'
    case 'usage_retention_run':
      return '执行用量保留归档'
    // 认证与安全事件
    case 'login':
      return '管理员登录'
    case 'login_failed':
      return '登录认证失败'
    case 'login_rate_limited':
      return '登录频率受限'
    case 'logout':
      return '退出登录'
    case 'change_password':
    case 'password_change':
      return '修改管理员密码'
    case 'setup':
    case 'setup_complete':
      return '首次系统安装'
    case 'csrf_rejected':
      return 'CSRF 校验拒绝'
    case 'origin_rejected':
      return '请求来源拒绝'
    case 'unauthorized':
      return '未认证访问拦截'
    case 'ip_blocked':
      return 'IP 访问策略拦截'
    default:
      return action || '管理操作'
  }
}

export function formatAdminOperationStatusLabel(
  status: AdminOperationStatus,
): string {
  switch (status) {
    case 'queued':
      return '排队中'
    case 'running':
      return '执行中'
    case 'cancel_requested':
      return '正在停止'
    case 'succeeded':
      return '已完成'
    case 'partial':
      return '部分成功'
    case 'failed':
      return '执行失败'
    case 'cancelled':
      return '已停止'
    case 'interrupted':
      return '服务重启中断'
    case 'rejected':
      return '已拒绝'
    case 'uncertain':
      return '结果待核对'
  }
}

export function formatAdminOperationItemStatusLabel(
  status: AdminOperationItemStatus,
): string {
  switch (status) {
    case 'queued':
      return '排队'
    case 'running':
      return '执行中'
    case 'succeeded':
      return '成功'
    case 'skipped':
      return '跳过'
    case 'failed':
      return '失败'
    case 'cancelled':
      return '已停止'
    case 'unknown':
      return '未确认'
  }
}

export function formatAccountJobReasonLabel(reasonCode?: string): string {
  if (!reasonCode) return ''
  switch (reasonCode.trim().toLowerCase()) {
    case 'account_disabled':
      return '账号已禁用'
    case 'probe_unsupported':
      return '渠道不支持探活'
    case 'refresh_unsupported':
      return '渠道不支持续期'
    case 'missing_refresh_token':
      return '缺少 Refresh Token'
    case 'already_enabled':
      return '已处于启用状态'
    case 'already_disabled':
      return '已处于禁用状态'
    case 'already_in_group':
      return '已在目标分组'
    case 'already_ungrouped':
      return '已为未分组'
    case 'account_not_found':
      return '目标账号不存在'
    case 'not_found':
      return '目标对象不存在'
    case 'account_deleted':
      return '目标账号已被删除'
    case 'target_deleted':
      return '目标对象已被删除'
    case 'proxy_unavailable':
      return '强制代理不可用'
    case 'rate_limited':
      return '触发上游限流 (429)'
    case 'rate_limit_exceeded':
      return '触发频率限制 (429)'
    case 'quota_exhausted':
      return '账号额度已耗尽'
    case 'credential_invalid':
      return '账号凭据已失效'
    case 'invalid_credentials':
      return '凭据校验未通过'
    case 'invalid_password':
      return '管理员密码错误'
    case 'upstream_unreachable':
      return '上游服务不可达'
    case 'generation_conflict':
      return '资源版本冲突'
    case 'stale_credential_conflict':
      return '凭据已被其他操作更新（跳过防覆盖）'
    case 'idempotency_conflict':
      return '幂等键参数冲突'
    case 'reference_conflict':
      return '存在关联引用冲突'
    case 'csrf_invalid':
    case 'csrf_missing':
      return 'CSRF 令牌校验失败'
    case 'origin_mismatch':
    case 'origin_rejected':
      return '请求来源不匹配'
    case 'ip_denied':
    case 'ip_not_allowed':
    case 'ip_blocked':
      return '来源 IP 被访问策略拒绝'
    case 'unauthorized':
      return '未通过身份认证'
    case 'forbidden':
      return '权限不足已拒绝'
    case 'validation_failed':
    case 'invalid_request':
      return '请求参数校验未通过'
    case 'cancelled':
    case 'cancel_requested':
      return '作业已停止'
    case 'cancelled_by_admin':
      return '已被管理员停止'
    case 'cancelled_in_flight':
      return '在途执行完成前收到停止请求'
    case 'response_lost':
    case 'outcome_unknown':
    case 'uncertain':
    case 'audit_persist_uncertain':
      return '结果未确认（请先核查现状，勿盲目重试）'
    case 'audit_unavailable':
    case 'audit_write_failed':
      return '审计写入不可用，已拒绝执行'
    case 'service_restarted':
    case 'interrupted':
      return '服务重启中断'
    case 'process_interrupted':
      return '服务进程重启中断'
    case 'paused_for_maintenance':
      return '因系统维护暂停'
    case 'maintenance_mode':
      return '系统处于维护模式'
    case 'rollback_succeeded':
      return '操作失败并已安全回滚'
    case 'rollback_failed':
      return '回滚失败（已进入维护态锁定）'
    case 'timeout':
      return '执行超时'
    case 'network_error':
      return '网络连接异常'
    case 'all_skipped':
      return '全部目标均已跳过'
    case 'partial_failure':
      return '部分目标执行失败'
    case 'all_failed':
      return '全部目标均执行失败'
    default:
      return reasonCode
  }
}

export function formatAdminDiffFieldLabel(fieldKey: string): string {
  switch (fieldKey.trim().toLowerCase()) {
    case 'name':
      return '名称'
    case 'enabled':
      return '启用状态'
    case 'status':
      return '状态'
    case 'channel':
    case 'source_type':
      return '渠道'
    case 'group_id':
      return '所属分组'
    case 'notes':
      return '备注'
    case 'proxy':
      return '代理配置'
    case 'default_proxy':
      return '默认代理出口'
    case 'fallback_proxy':
      return '备用代理出口'
    case 'allowed_channels':
      return '渠道授权范围'
    case 'allowed_routes':
      return 'ChatGPT 线路限制'
    case 'ip_allow':
      return 'IP 允许名单'
    case 'ip_deny':
      return 'IP 拒绝名单'
    case 'trusted_proxies':
      return '受信反向代理'
    case 'mode':
      return '运行模式'
    case 'nodes':
      return '节点列表'
    case 'default_node_id':
      return '默认存储节点'
    case 'retention_days':
      return '保留天数'
    case 'tags':
      return '图片标签'
    case 'access_token':
      return 'Access Token'
    case 'refresh_token':
      return 'Refresh Token'
    case 'session_token':
      return 'Session Token'
    case 'cookie':
      return 'Cookie'
    case 'password':
    case 'admin_password':
      return '管理员密码'
    case 'passphrase':
      return '归档加密口令'
    case 'secret_access_key':
      return '远端存储密钥'
    case 'api_key':
    case 'key':
    case 'key_hash':
    case 'credential':
      return '应用密钥凭据'
    case 'key_prefix':
      return '密钥前缀'
    case 'image_model_name':
      return 'ChatGPT 对外生图模型'
    case 'image_account_daily_limit':
      return '单号每日生图上限'
    case 'deleted':
      return '对象删除标记'
    case 'cooldown':
    case 'cooldown_until':
      return '冷却状态'
    default:
      return fieldKey
  }
}

export function formatAdminScopeKeyLabel(key: string): string {
  switch (key.trim().toLowerCase()) {
    case 'channel':
    case 'source_type':
      return '渠道'
    case 'status':
      return '状态'
    case 'group_id':
      return '分组 ID'
    case 'target_group_id':
      return '目标分组'
    case 'clear_group':
      return '移出分组'
    case 'filter':
      return '筛选条件'
    case 'ids_count':
    case 'count':
    case 'target_count':
      return '目标数量'
    case 'deleted_count':
      return '删除数量'
    case 'mode':
      return '执行模式'
    case 'node_id':
      return '存储节点'
    case 'include_images':
      return '包含暂存原图'
    case 'encrypted':
      return '是否加密'
    case 'reason':
      return '操作备注'
    case 'resolution_action':
      return '裁决动作'
    case 'route':
    case 'method':
      return '请求路径'
    case 'source_operation_id':
      return '原恢复操作 ID'
    case 'source_generation':
      return '恢复前代次'
    case 'restored_generation':
      return '恢复后代次'
    case 'window_seconds':
      return '限流窗口秒数'
    case 'suppressed_count':
      return '已折叠次数'
    case 'status_mode':
      return '状态口径'
    case 'keyword':
      return '检索关键词'
    default:
      return key
  }
}

/**
 * 判断该条操作记录是否表示目标对象已被删除（需在详情中显式标注历史快照，绝不假装对象仍存在）。
 */
export function isTargetDeletedOperation(op: AdminOperationHeader): boolean {
  const act = op.action.trim().toLowerCase()
  if (
    op.status === 'succeeded' &&
    (act === 'delete' ||
      act === 'batch_delete' ||
      act === 'account_delete' ||
      act === 'delete_group' ||
      act === 'account_group_delete' ||
      act === 'key_delete' ||
      act === 'delete_profile' ||
      act === 'proxy_profile_delete' ||
      act === 'proxy_group_delete' ||
      act === 'delete_tag' ||
      act === 'delete_global_tag' ||
      act === 'image_tag_delete')
  ) {
    return true
  }
  const reason = (op.reasonCode ?? '').trim().toLowerCase()
  if (reason === 'account_deleted' || reason === 'target_deleted') {
    return true
  }
  if (op.diff && op.diff.deleted === true) {
    return true
  }
  return false
}

/**
 * 格式化管理操作耗时（支持毫秒/秒/分；进行中操作按当前时间动态展示或显示「进行中」）。
 */
export function formatAdminOperationDuration(
  op: Pick<
    AdminOperationHeader,
    'status' | 'createdAtMs' | 'startedAtMs' | 'finishedAtMs' | 'updatedAtMs'
  >,
  nowMs?: number,
): string {
  const isActive =
    op.status === 'queued' ||
    op.status === 'running' ||
    op.status === 'cancel_requested'
  const start =
    op.startedAtMs && op.startedAtMs > 0 ? op.startedAtMs : op.createdAtMs

  if (isActive) {
    if (!start || start <= 0) return '进行中'
    const refNow =
      typeof nowMs === 'number' && Number.isFinite(nowMs)
        ? nowMs
        : op.updatedAtMs > start
          ? op.updatedAtMs
          : 0
    if (!refNow) return '进行中'
    const elapsed = Math.max(0, refNow - start)
    if (elapsed < 1000) return '进行中'
    return `进行中 · ${formatElapsedMs(elapsed)}`
  }

  const end =
    op.finishedAtMs && op.finishedAtMs > 0 ? op.finishedAtMs : op.updatedAtMs
  if (!start || !end || end < start) return '—'
  return formatElapsedMs(end - start)
}

export function formatElapsedMs(durationMs: number): string {
  if (!Number.isFinite(durationMs) || durationMs < 0) return '—'
  if (durationMs < 1000) {
    return `${Math.round(durationMs)} ms`
  }
  const totalSeconds = durationMs / 1000
  if (totalSeconds < 60) {
    return `${totalSeconds.toFixed(totalSeconds < 10 ? 1 : 0)} 秒`
  }
  const mins = Math.floor(totalSeconds / 60)
  const secs = Math.round(totalSeconds % 60)
  if (mins < 60) {
    return secs > 0 ? `${mins} 分 ${secs} 秒` : `${mins} 分`
  }
  const hours = Math.floor(mins / 60)
  const remMins = mins % 60
  return remMins > 0 ? `${hours} 小时 ${remMins} 分` : `${hours} 小时`
}

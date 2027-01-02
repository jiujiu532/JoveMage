package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// HeaderAuditStatus 在已提交副作用后但终态审计落盘失败时写入响应头，如实向调用方通告待核对状态（绝不谎报未执行）。
const HeaderAuditStatus = "X-Jovemage-Audit-Status"

const (
	auditFinalizeTimeout   = 5 * time.Second
	auditBestEffortTimeout = 400 * time.Millisecond
)

// computeAuditRequestFingerprint 基于规范化请求输入计算稳定单向 SHA-256 请求指纹（绝不落库明文秘密），
// 与执行结果计数、随机生成 ID（如 key_id）彻底解耦，保障 P-TX 及非 SQL 兜底模式跨动作/重启幂等判定一致。
func computeAuditRequestFingerprint(module, action string, payload any) string {
	normMod := strings.ToLower(strings.TrimSpace(module))
	normAct := strings.ToLower(strings.TrimSpace(action))
	raw, err := json.Marshal(map[string]any{
		"module":  normMod,
		"action":  normAct,
		"payload": payload,
	})
	if err != nil {
		return storage.HashKeySHA256(normMod + ":" + normAct)
	}
	return storage.HashKeySHA256(string(raw))
}

// AdminAuditStrategy 描述单条管理路由的 C03 审计接线策略。
type AdminAuditStrategy string

const (
	AuditStrategySQLTx          AdminAuditStrategy = "P-TX"
	AuditStrategyTwoPhaseStrict AdminAuditStrategy = "P-2P-STRICT"
	AuditStrategyNoBlockLogout  AdminAuditStrategy = "P-NO-BLOCK"
	AuditStrategyPostBestEffort AdminAuditStrategy = "P-POST-BEST-EFFORT"
	AuditStrategyC02Native      AdminAuditStrategy = "C02-NATIVE"
	AuditStrategyExcludedRead   AdminAuditStrategy = "EXCLUDED-READONLY"
)

// AdminRouteAuditEntry 记录单条管理端写路由或有副作用下载路由的审计覆盖契约，
// 供 TestC03AdminRouteAuditCoverageGuard 与真实 Gin 路由表逐条对账，防止新增写接口漏接审计。
type AdminRouteAuditEntry struct {
	Method   string
	Path     string
	Module   string
	Action   string
	Strategy AdminAuditStrategy
	Reason   string
}

// adminRouteAuditCatalog 是 C03 全域管理写路由与有副作用下载路由的单一事实源覆盖清单。
func adminRouteAuditCatalog() []AdminRouteAuditEntry {
	return []AdminRouteAuditEntry{
		// 认证与安装（/auth/*）
		{Method: http.MethodPost, Path: "/auth/setup", Module: "auth", Action: "setup_complete", Strategy: AuditStrategyPostBestEffort, Reason: "首次安装激活运行态后尽力记录安装完成事实（不含密码与 DSN）"},
		{Method: http.MethodPost, Path: "/auth/login", Module: "auth", Action: "login", Strategy: AuditStrategyTwoPhaseStrict, Reason: "签发会话前落库成功登录；失败与限流按 SecurityEventLimiter 记 unauthenticated_security"},
		{Method: http.MethodPost, Path: "/auth/logout", Module: "auth", Action: "logout", Strategy: AuditStrategyNoBlockLogout, Reason: "先撤销会话与清 Cookie 再尽力记录退出，审计故障绝不阻断安全退出"},
		{Method: http.MethodPost, Path: "/api/auth/password", Module: "auth", Action: "password_change", Strategy: AuditStrategyTwoPhaseStrict, Reason: "改密前落意图，改密后立即撤销全部会话并仅记录 changed:true"},

		// 系统设置与访问控制
		{Method: http.MethodPost, Path: "/api/settings", Module: "settings", Action: "settings_update", Strategy: AuditStrategyTwoPhaseStrict, Reason: "复合配置更新两阶段留痕，幂等重放不重记，部分失败如实记 partial"},
		{Method: http.MethodPost, Path: "/api/security/ip-policy", Module: "security", Action: "ip_policy_update", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务原子写全站 IP 黑白名单与可信代理"},

		// 账号池与账号分组（P-TX 与兼容远端操作）
		{Method: http.MethodPost, Path: "/api/accounts", Module: "accounts", Action: "account_import", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务导入已有账号，绝不落库明文凭据"},
		{Method: http.MethodDelete, Path: "/api/accounts", Module: "accounts", Action: "account_delete", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务删除账号，删前保留不透明 ID 与安全名称快照"},
		{Method: http.MethodPost, Path: "/api/accounts/update", Module: "accounts", Action: "account_update", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务更新账号，凭据字段折叠为 changed:true"},
		{Method: http.MethodPost, Path: "/api/accounts/batch-update", Module: "accounts", Action: "account_batch_update", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务批量更新账号状态，部分未命中记 partial"},
		{Method: http.MethodPost, Path: "/api/accounts/probe", Module: "accounts", Action: "account_probe_legacy", Strategy: AuditStrategyTwoPhaseStrict, Reason: "兼容同步探活两阶段留痕"},
		{Method: http.MethodPost, Path: "/api/accounts/refresh", Module: "accounts", Action: "account_refresh_legacy", Strategy: AuditStrategyTwoPhaseStrict, Reason: "兼容同步续期两阶段留痕"},
		{Method: http.MethodPost, Path: "/api/accounts/group", Module: "accounts", Action: "account_group_bind", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务绑定/解绑账号分组"},
		{Method: http.MethodPost, Path: "/api/accounts/:id/clear-cooldown", Module: "accounts", Action: "account_clear_cooldown", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务解除单账号冷却与限流状态"},
		{Method: http.MethodPost, Path: "/api/account-groups", Module: "accounts", Action: "account_group_upsert", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务创建或更新账号分组"},
		{Method: http.MethodDelete, Path: "/api/account-groups/:group_id", Module: "accounts", Action: "account_group_delete", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务删除账号分组并保留名称与解绑数快照"},

		// C02 原生批次与只读预览（显式排除，严禁双写或噪声）
		{Method: http.MethodPost, Path: "/api/account-jobs/preview", Module: "accounts", Action: "", Strategy: AuditStrategyExcludedRead, Reason: "只读预览接口，零副作用、不入审计表"},
		{Method: http.MethodPost, Path: "/api/account-jobs", Module: "accounts", Action: "", Strategy: AuditStrategyC02Native, Reason: "由 AccountJobEngine.Submit 原生写入唯一 batch_job 头记录，严禁双写"},
		{Method: http.MethodPost, Path: "/api/admin-operations/:id/cancel", Module: "accounts", Action: "", Strategy: AuditStrategyC02Native, Reason: "由 ops.Store.RequestCancel 原地更新批次状态与取消事件，严禁另建业务头"},

		// 应用 API 密钥
		{Method: http.MethodPost, Path: "/api/keys", Module: "keys", Action: "key_create", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务创建应用密钥，禁记 raw_key 与 key_hash"},
		{Method: http.MethodPatch, Path: "/api/keys/:id", Module: "keys", Action: "key_update", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务更新应用密钥配置与 IP 名单"},
		{Method: http.MethodPost, Path: "/api/keys/:id", Module: "keys", Action: "key_update", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务更新应用密钥（POST 兼容入口）"},
		{Method: http.MethodDelete, Path: "/api/keys/:id", Module: "keys", Action: "key_delete", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务删除应用密钥并保留名称与前缀快照"},
		{Method: http.MethodPost, Path: "/api/keys/:id/rotate", Module: "keys", Action: "key_rotate", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务轮换应用密钥，仅记录前缀变化与 credential changed:true"},

		// 代理池
		{Method: http.MethodPost, Path: "/api/proxy/profiles", Module: "proxy", Action: "proxy_profile_upsert", Strategy: AuditStrategyTwoPhaseStrict, Reason: "配置文件写两阶段留痕，代理凭据脱敏"},
		{Method: http.MethodDelete, Path: "/api/proxy/profiles/:profile_id", Module: "proxy", Action: "proxy_profile_delete", Strategy: AuditStrategyTwoPhaseStrict, Reason: "配置文件删两阶段留痕并保留对象快照"},
		{Method: http.MethodPost, Path: "/api/proxy/groups", Module: "proxy", Action: "proxy_group_upsert", Strategy: AuditStrategyTwoPhaseStrict, Reason: "配置文件写两阶段留痕，节点 URL 脱敏"},
		{Method: http.MethodDelete, Path: "/api/proxy/groups/:group_id", Module: "proxy", Action: "proxy_group_delete", Strategy: AuditStrategyTwoPhaseStrict, Reason: "配置文件删两阶段留痕并保留对象快照"},
		{Method: http.MethodPost, Path: "/api/proxy/test", Module: "proxy", Action: "proxy_test", Strategy: AuditStrategyTwoPhaseStrict, Reason: "管理员主动网络探测两阶段留痕，目标代理 URL 脱敏"},

		// 旧版任务兼容接口
		{Method: http.MethodPost, Path: "/api/tasks", Module: "accounts", Action: "legacy_task_submit", Strategy: AuditStrategyTwoPhaseStrict, Reason: "兼容旧版任务提交入口两阶段留痕"},
		{Method: http.MethodPost, Path: "/api/tasks/:id/cancel", Module: "accounts", Action: "legacy_task_cancel", Strategy: AuditStrategyTwoPhaseStrict, Reason: "兼容旧版任务取消入口两阶段留痕"},

		// 图库标签与存储媒体运维
		{Method: http.MethodPost, Path: "/api/images/tags", Module: "gallery", Action: "image_tags_set", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务设置单图标签集合"},
		{Method: http.MethodDelete, Path: "/api/images/tags/:tag", Module: "gallery", Action: "image_tag_delete", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务全局删除标签"},
		{Method: http.MethodPost, Path: "/api/storage/webdav/test", Module: "storage", Action: "webdav_test", Strategy: AuditStrategyTwoPhaseStrict, Reason: "管理员主动 WebDAV 连通性探测，严禁记录口令"},
		{Method: http.MethodPost, Path: "/api/images/reconcile", Module: "storage", Action: "storage_reconcile", Strategy: AuditStrategyTwoPhaseStrict, Reason: "管理员显式原图/远端核验两阶段留痕"},
		{Method: http.MethodPost, Path: "/api/images/sync/history", Module: "storage", Action: "storage_sync_history", Strategy: AuditStrategyTwoPhaseStrict, Reason: "管理员手动触发历史补传两阶段留痕"},
		{Method: http.MethodPost, Path: "/api/images/sync/retry", Module: "storage", Action: "storage_sync_retry", Strategy: AuditStrategyTwoPhaseStrict, Reason: "管理员手动重试失败补传任务两阶段留痕"},
		{Method: http.MethodPost, Path: "/api/images/retention/run", Module: "storage", Action: "storage_retention_run", Strategy: AuditStrategyTwoPhaseStrict, Reason: "管理员手动触发三通道保留期清理两阶段留痕"},

		// 日志与用量管理
		{Method: http.MethodPost, Path: "/api/logs/delete", Module: "logs", Action: "call_logs_delete", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务主动清理调用日志，禁记原始日志正文"},
		{Method: http.MethodPost, Path: "/api/calls/delete", Module: "logs", Action: "call_records_delete", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务主动清理外部调用日志（仅删 jm_call_records），绝不触碰任务账本、防重、用量、产物与审计"},
		{Method: http.MethodPost, Path: "/api/usage/append", Module: "logs", Action: "usage_append", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务手工追加渠道用量记录"},
		{Method: http.MethodPost, Path: "/api/usage/retention", Module: "logs", Action: "usage_retention_run", Strategy: AuditStrategySQLTx, Reason: "SQL 同事务手工执行用量保留归档"},

		// 备份与恢复（含受保护下载 GET）
		{Method: http.MethodPost, Path: "/api/backups", Module: "backups", Action: "backup_create", Strategy: AuditStrategyTwoPhaseStrict, Reason: "备份创建两阶段留痕，禁记口令与归档正文"},
		{Method: http.MethodPost, Path: "/api/backups/upload", Module: "backups", Action: "backup_upload", Strategy: AuditStrategyTwoPhaseStrict, Reason: "备份上传两阶段留痕，禁记归档正文"},
		{Method: http.MethodPost, Path: "/api/backups/inspect", Module: "backups", Action: "backup_inspect", Strategy: AuditStrategyTwoPhaseStrict, Reason: "备份预检两阶段留痕，禁记口令"},
		{Method: http.MethodPost, Path: "/api/backups/restore", Module: "backups", Action: "backup_restore", Strategy: AuditStrategyTwoPhaseStrict, Reason: "备份恢复两阶段留痕并在 console_generation 推进后于新代次落关联核验记录"},
		{Method: http.MethodGet, Path: "/api/backups/:id/download", Module: "backups", Action: "backup_download", Strategy: AuditStrategyTwoPhaseStrict, Reason: "有敏感数据流出的受保护下载（仅 GET 不含 HEAD），仅证实服务端传输字节与完整性"},

		// 管理员单图诊断与待核验裁决
		{Method: http.MethodPost, Path: "/api/diagnostics/images", Module: "diagnostics", Action: "diagnostic_image_run", Strategy: AuditStrategyTwoPhaseStrict, Reason: "管理员单图检测两阶段留痕，禁记 prompt 与图片二进制"},
		{Method: http.MethodPost, Path: "/api/diagnostics/pending-verifications/:id/resolve", Module: "diagnostics", Action: "pending_verification_resolve", Strategy: AuditStrategyTwoPhaseStrict, Reason: "待核验人工裁决两阶段留痕，禁记 resolution_token 与图片二进制"},
	}
}

// securityEventLimiter 返回 Server 级唯一未认证安全事件限流器（懒初始化，默认 60s / MaxSources=1024）。
func (s *Server) securityEventLimiter() *ops.SecurityEventLimiter {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	custom := s.securityLimiter
	s.runtimeMu.RUnlock()
	if custom != nil {
		return custom
	}
	s.securityLimiterOnce.Do(func() {
		s.runtimeMu.Lock()
		if s.securityLimiter == nil {
			s.securityLimiter = ops.NewSecurityEventLimiter(ops.SecurityEventLimiterOptions{})
		}
		s.runtimeMu.Unlock()
	})
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	return s.securityLimiter
}

// SetSecurityEventLimiter 允许离线测试注入确定性时钟或窗口大小的未认证安全事件限流器。
func (s *Server) SetSecurityEventLimiter(limiter *ops.SecurityEventLimiter) {
	if s == nil {
		return
	}
	s.runtimeMu.Lock()
	s.securityLimiter = limiter
	s.runtimeMu.Unlock()
}

// writeAuditUnavailable 统一输出 503 audit_unavailable 响应（严禁在审计不可用时静默放行高影响写）。
func (s *Server) writeAuditUnavailable(w http.ResponseWriter, r *http.Request) {
	protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
		"detail": map[string]any{
			"error": "操作审计写入不可用，已拒绝执行该变更",
			"code":  "audit_unavailable",
		},
	})
}

func auditFinalizeContext(r *http.Request) (context.Context, context.CancelFunc) {
	base := context.Background()
	if r != nil && r.Context() != nil {
		base = context.WithoutCancel(r.Context())
	}
	return context.WithTimeout(base, auditFinalizeTimeout)
}

func (s *Server) populateAdminAuditMeta(r *http.Request, identity *auth.Identity, req ops.SyncOperationInput) ops.SyncOperationInput {
	if strings.TrimSpace(req.Kind) == "" {
		req.Kind = ops.OpKindSync
	}
	if strings.TrimSpace(req.ActorType) == "" {
		req.ActorType = "admin"
	}
	if req.ActorType == "admin" && strings.TrimSpace(req.ActorID) == "" {
		req.ActorID = adminActorID(identity)
	}
	if strings.TrimSpace(req.SourceIP) == "" && r != nil {
		req.SourceIP = s.resolveClientIP(r)
	}
	if strings.TrimSpace(req.ScopeKind) == "" {
		req.ScopeKind = ops.ScopeKindSingle
	}
	return req
}

// syncAuditSession 管理单次 P-2P-STRICT 两阶段同步操作的生命周期（Begin -> Finalize）。
type syncAuditSession struct {
	srv             *Server
	store           *ops.Store
	opID            string
	alreadyTerminal bool
	genBefore       uint64
	baseReq         ops.SyncOperationInput
}

func (a *syncAuditSession) OperationID() string {
	if a == nil {
		return ""
	}
	return a.opID
}

// beginStrictSyncAudit 执行 P-2P-STRICT 写前登记：
//   - OpsStore == nil 时兼容纯内存老单测直接放行；
//   - OpsStore != nil 时必须先成功写入 running 意图头，否则返回 503 audit_unavailable（或 409 idempotency_conflict）阻断写入。
func (s *Server) beginStrictSyncAudit(w http.ResponseWriter, r *http.Request, identity *auth.Identity, req ops.SyncOperationInput) (*syncAuditSession, bool) {
	store := s.opsStore()
	if store == nil {
		return &syncAuditSession{srv: s}, true
	}
	prepared := s.populateAdminAuditMeta(r, identity, req)
	hdr, err := store.BeginSyncOperation(r.Context(), prepared)
	if err != nil {
		if errors.Is(err, ops.ErrIdempotencyConflict) {
			protocol.WriteJSONFor(w, r.Method, http.StatusConflict, map[string]any{
				"detail": map[string]any{
					"error": "相同的幂等键已用于不同参数的请求",
					"code":  "idempotency_conflict",
				},
			})
			return nil, false
		}
		if s.Logger != nil {
			s.Logger.Error(map[string]any{
				"event":  "admin_audit_begin_failed",
				"module": prepared.Module,
				"action": prepared.Action,
				"error":  ops.SanitizeText(err.Error(), 300),
			})
		}
		s.writeAuditUnavailable(w, r)
		return nil, false
	}
	return &syncAuditSession{
		srv:             s,
		store:           store,
		opID:            hdr.OperationID,
		alreadyTerminal: ops.IsTerminalOpStatus(hdr.Status),
		genBefore:       hdr.InstanceGeneration,
		baseReq:         prepared,
	}, true
}

// Finalize 将两阶段操作收敛至终态；若副作用已提交但终态落盘失败，写入 X-Jovemage-Audit-Status: uncertain 并告警。
func (a *syncAuditSession) Finalize(w http.ResponseWriter, r *http.Request, fin ops.FinalizeSyncInput) (ops.OperationHeader, bool) {
	if a == nil || a.store == nil || a.opID == "" || a.alreadyTerminal {
		return ops.OperationHeader{}, true
	}
	ctx, cancel := auditFinalizeContext(r)
	defer cancel()
	hdr, err := a.store.FinalizeSyncOperation(ctx, a.opID, fin)
	if err != nil {
		if w != nil {
			w.Header().Set(HeaderAuditStatus, ops.OpStatusUncertain)
		}
		if a.srv != nil && a.srv.Logger != nil {
			a.srv.Logger.Warning(map[string]any{
				"event":        "admin_audit_finalize_failed",
				"operation_id": a.opID,
				"module":       a.baseReq.Module,
				"action":       a.baseReq.Action,
				"target_state": fin.Status,
				"error":        ops.SanitizeText(err.Error(), 300),
			})
		}
		return ops.OperationHeader{}, false
	}
	return hdr, true
}

// FinalizeAndLinkOnGenerationChange 用于 POST /api/backups/restore：
// 先将旧代次操作头收敛为终态；若恢复/回滚推进了 console_generation，在新代次再落一条关联终态核验记录，
// 确保维护态解除后管理员无需切旧代次即可在默认视图查证恢复结果，并返回恢复后可直接定位的操作 ID（供 J14）。
func (a *syncAuditSession) FinalizeAndLinkOnGenerationChange(w http.ResponseWriter, r *http.Request, fin ops.FinalizeSyncInput) string {
	if a == nil || a.store == nil || a.opID == "" {
		return ""
	}
	hdr, ok := a.Finalize(w, r, fin)
	ctx, cancel := auditFinalizeContext(r)
	defer cancel()
	curGen, err := a.store.CurrentGeneration(ctx)
	if err != nil {
		if w != nil {
			w.Header().Set(HeaderAuditStatus, ops.OpStatusUncertain)
		}
		if a.srv != nil && a.srv.Logger != nil {
			a.srv.Logger.Warning(map[string]any{
				"event":        "admin_audit_restore_generation_check_failed",
				"operation_id": a.opID,
				"module":       a.baseReq.Module,
				"action":       a.baseReq.Action,
				"error":        ops.SanitizeText(err.Error(), 300),
			})
		}
		// 无法确认是否已换代时绝不返回旧代次 opID 给 J14，由前端安全降级。
		return ""
	}
	if curGen == 0 || curGen == a.genBefore {
		if ok {
			return a.opID
		}
		return ""
	}
	linkedScope := map[string]any{
		"source_operation_id": a.opID,
		"source_generation":   a.genBefore,
		"restored_generation": curGen,
	}
	for k, v := range fin.Scope {
		linkedScope[k] = v
	}
	targetType := fin.TargetType
	if targetType == "" {
		targetType = a.baseReq.TargetType
	}
	targetID := fin.TargetID
	if targetID == "" {
		targetID = a.baseReq.TargetID
	}
	targetLabel := fin.TargetLabel
	if targetLabel == "" {
		targetLabel = a.baseReq.TargetLabel
	}
	summary := fin.Summary
	if summary == "" {
		summary = hdr.Summary
	}
	linkedHdr, recErr := a.store.RecordSyncOperation(ctx, ops.SyncOperationInput{
		Module:      a.baseReq.Module,
		Action:      a.baseReq.Action,
		Kind:        ops.OpKindSync,
		Status:      fin.Status,
		ActorType:   a.baseReq.ActorType,
		ActorID:     a.baseReq.ActorID,
		SourceIP:    a.baseReq.SourceIP,
		TargetType:  targetType,
		TargetID:    targetID,
		TargetLabel: targetLabel,
		ScopeKind:   a.baseReq.ScopeKind,
		Scope:       linkedScope,
		Diff:        fin.Diff,
		ReasonCode:  fin.ReasonCode,
		Summary:     summary,
		EventLevel:  fin.EventLevel,
		EventType:   "restore_verified",
		EventMessage: summary,
		EventMeta: map[string]any{
			"source_operation_id": a.opID,
			"source_generation":   a.genBefore,
			"restored_generation": curGen,
		},
	})
	if recErr != nil {
		if w != nil {
			w.Header().Set(HeaderAuditStatus, ops.OpStatusUncertain)
		}
		if a.srv != nil && a.srv.Logger != nil {
			a.srv.Logger.Warning(map[string]any{
				"event":        "admin_audit_restore_link_failed",
				"operation_id": a.opID,
				"error":        ops.SanitizeText(recErr.Error(), 300),
			})
		}
		// 已换代但新代次关联落盘失败时绝不回退返回旧代次 opID（严防 J14 越代定位或指向未终态记录）。
		return ""
	}
	if linkedHdr.OperationID != "" {
		return linkedHdr.OperationID
	}
	return ""
}

// txAuditHandle 统一管理 P-TX（SQL 同事务审计）及非 SQL 仓储测试兜底（自动降级到 P-2P-STRICT）。
type txAuditHandle struct {
	srv      *Server
	store    *ops.Store
	rec      *ops.TxAuditRecorder
	fallback *syncAuditSession
	baseReq  ops.SyncOperationInput
}

func (s *Server) beginSQLTxAudit(w http.ResponseWriter, r *http.Request, identity *auth.Identity, isSQLRepo bool, req ops.SyncOperationInput) (context.Context, *txAuditHandle, bool) {
	store := s.opsStore()
	if store == nil {
		return r.Context(), &txAuditHandle{srv: s}, true
	}
	prepared := s.populateAdminAuditMeta(r, identity, req)
	if isSQLRepo {
		auditCtx, rec := ops.WithTxAuditDetail(r.Context(), store.BuildSyncTxAuditFunc(prepared))
		return auditCtx, &txAuditHandle{
			srv:     s,
			store:   store,
			rec:     rec,
			baseReq: prepared,
		}, true
	}
	// 非 SQL 仓储（如旧 JSON/内存仓储单测）在装配了 OpsStore 时自动走两阶段严格保护。
	sess, ok := s.beginStrictSyncAudit(w, r, identity, prepared)
	if !ok {
		return r.Context(), nil, false
	}
	return r.Context(), &txAuditHandle{
		srv:      s,
		store:    store,
		fallback: sess,
		baseReq:  prepared,
	}, true
}

// FinalizeFallback 仅在非 SQL 兜底模式或 SQL 提前返回（未进入 WithTx 且非幂等重放）时补录终态审计。
func (h *txAuditHandle) FinalizeFallback(w http.ResponseWriter, r *http.Request, idempotentReplay bool, fin ops.FinalizeSyncInput) {
	if h == nil || idempotentReplay {
		return
	}
	if h.fallback != nil {
		h.fallback.Finalize(w, r, fin)
		return
	}
	if h.store == nil || (h.rec != nil && h.rec.Called()) {
		return
	}
	// SQL 仓储提前返回（如 SQLLogsDomain.Delete 空 ID 列表）：按当前参数补记同步审计行。
	ctx, cancel := auditFinalizeContext(r)
	defer cancel()
	merged := h.baseReq
	merged.IdempotencyKey = ""
	if fin.Status != "" {
		merged.Status = fin.Status
	} else {
		merged.Status = ops.OpStatusSucceeded
	}
	if fin.TargetType != "" {
		merged.TargetType = fin.TargetType
	}
	if fin.TargetID != "" {
		merged.TargetID = fin.TargetID
	}
	if fin.TargetLabel != "" {
		merged.TargetLabel = fin.TargetLabel
	}
	if fin.Scope != nil {
		merged.Scope = fin.Scope
	}
	if fin.Diff != nil {
		merged.Diff = fin.Diff
	}
	if fin.ReasonCode != "" {
		merged.ReasonCode = fin.ReasonCode
	}
	if fin.Summary != "" {
		merged.Summary = fin.Summary
	}
	if _, err := h.store.RecordSyncOperation(ctx, merged); err != nil && w != nil {
		w.Header().Set(HeaderAuditStatus, ops.OpStatusUncertain)
	}
}

// RecordFailure 在 P-TX 或兜底写失败/被拒绝时记录 rejected 或 failed（若本身为 ErrAuditUnavailable 或 ErrAuditIdempotencyConflict 则不再二次写）。
func (h *txAuditHandle) RecordFailure(r *http.Request, err error, status, reasonCode, summary string) {
	if h == nil || errors.Is(err, storage.ErrAuditUnavailable) || errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		return
	}
	if status == "" {
		status = ops.OpStatusRejected
	}
	if h.fallback != nil {
		h.fallback.Finalize(nil, r, ops.FinalizeSyncInput{
			Status:                status,
			ReasonCode:            reasonCode,
			Summary:               summary,
			ReleaseIdempotencyKey: true,
		})
		return
	}
	if h.store == nil || (h.rec != nil && h.rec.Called()) {
		return
	}
	ctx, cancel := auditFinalizeContext(r)
	defer cancel()
	recReq := h.baseReq
	recReq.IdempotencyKey = ""
	recReq.Status = status
	recReq.ReasonCode = reasonCode
	if summary != "" {
		recReq.Summary = summary
	}
	recReq.EventType = status
	if status == ops.OpStatusRejected {
		recReq.EventLevel = "warn"
	} else {
		recReq.EventLevel = "error"
	}
	recReq.EventMessage = recReq.Summary
	_, _ = h.store.RecordSyncOperation(ctx, recReq)
}

// recordRejectedSyncAudit 用于参数校验或前置拦截即被拒绝的管理员写请求（尽力留痕，不占用幂等键）。
func (s *Server) recordRejectedSyncAudit(
	r *http.Request,
	identity *auth.Identity,
	module, action, targetType, targetID, targetLabel, reasonCode, summary string,
) {
	s.recordSyncOutcomeAudit(r, identity, module, action, targetType, targetID, targetLabel, ops.OpStatusRejected, reasonCode, summary)
}

// recordSyncOutcomeAudit 用于前置拒绝（rejected）或非业务执行期 I/O 错误（failed）的尽力留痕（不占用幂等键）。
func (s *Server) recordSyncOutcomeAudit(
	r *http.Request,
	identity *auth.Identity,
	module, action, targetType, targetID, targetLabel, status, reasonCode, summary string,
) {
	store := s.opsStore()
	if store == nil {
		return
	}
	if status == "" {
		status = ops.OpStatusRejected
	}
	evLevel := "warn"
	evType := status
	if status == ops.OpStatusFailed {
		evLevel = "error"
	}
	ctx, cancel := auditFinalizeContext(r)
	defer cancel()
	req := s.populateAdminAuditMeta(r, identity, ops.SyncOperationInput{
		Module:       module,
		Action:       action,
		Kind:         ops.OpKindSync,
		Status:       status,
		TargetType:   targetType,
		TargetID:     targetID,
		TargetLabel:  targetLabel,
		ReasonCode:   reasonCode,
		Summary:      summary,
		EventLevel:   evLevel,
		EventType:    evType,
		EventMessage: summary,
	})
	_, _ = store.RecordSyncOperation(ctx, req)
}

// recordBestEffortSyncAudit 用于允许放行但尽力留痕的操作（如 POST /auth/logout 与 POST /auth/setup），
// 采用短超时（400ms）防止数据库悬挂阻塞管理员安全退出或首装收口。
func (s *Server) recordBestEffortSyncAudit(r *http.Request, identity *auth.Identity, req ops.SyncOperationInput) {
	store := s.opsStore()
	if store == nil {
		return
	}
	base := context.Background()
	if r != nil && r.Context() != nil {
		base = context.WithoutCancel(r.Context())
	}
	ctx, cancel := context.WithTimeout(base, auditBestEffortTimeout)
	defer cancel()
	prepared := s.populateAdminAuditMeta(r, identity, req)
	if prepared.Status == "" {
		prepared.Status = ops.OpStatusSucceeded
	}
	if prepared.EventType == "" {
		prepared.EventType = "completed"
		prepared.EventLevel = "info"
		prepared.EventMessage = prepared.Summary
	}
	if _, err := store.RecordSyncOperation(ctx, prepared); err != nil && s.Logger != nil {
		s.Logger.Warning(map[string]any{
			"event":  "admin_audit_best_effort_failed",
			"module": prepared.Module,
			"action": prepared.Action,
			"error":  ops.SanitizeText(err.Error(), 300),
		})
	}
}

// recordUnauthenticatedSecurityEvent 按 SecurityEventLimiter 60s 滑动窗口限频写入未认证安全事件
// （actor_type="unauthenticated_security", actor_id="", kind="security_event"），绝不伪造已认证管理员；
// 直接使用 r.Context()（不加 WithoutCancel）叠加短超时（400ms），避免数据库悬挂放大未认证连接占用。
func (s *Server) recordUnauthenticatedSecurityEvent(r *http.Request, action, reasonCode, summary string) {
	store := s.opsStore()
	if store == nil {
		return
	}
	sourceIP := s.resolveClientIP(r)
	limiter := s.securityEventLimiter()
	decision := limiter.Allow(sourceIP, action)
	if !decision.Allow {
		return
	}
	base := context.Background()
	if r != nil && r.Context() != nil {
		base = r.Context()
	}
	ctx, cancel := context.WithTimeout(base, auditBestEffortTimeout)
	defer cancel()
	scope := map[string]any{
		"window_seconds":   decision.WindowSeconds,
		"suppressed_count": decision.SuppressedCount,
	}
	_, err := store.RecordSyncOperation(ctx, ops.SyncOperationInput{
		Module:       "auth",
		Action:       action,
		Kind:         ops.OpKindSecurityEvent,
		Status:       ops.OpStatusRejected,
		ActorType:    "unauthenticated_security",
		ActorID:      "",
		SourceIP:     sourceIP,
		TargetType:   "session",
		TargetID:     "admin_login",
		TargetLabel:  "管理员登录入口",
		ScopeKind:    ops.ScopeKindSingle,
		Scope:        scope,
		ReasonCode:   reasonCode,
		Summary:      summary,
		EventLevel:   "warn",
		EventType:    "security_event",
		EventMessage: summary,
		EventMeta:    scope,
	})
	if err != nil && s.Logger != nil {
		s.Logger.Warning(map[string]any{
			"event":  "security_event_audit_failed",
			"action": action,
			"error":  ops.SanitizeText(err.Error(), 200),
		})
	}
}

// auditCountingResponseWriter 包装 http.ResponseWriter 以准确记录服务端实际发送字节数、状态码与传输错误，
// 供 GET /api/backups/:id/download 严格仅证实服务端传输结果。
type auditCountingResponseWriter struct {
	http.ResponseWriter
	statusCode  int
	wroteHeader bool
	bytesSent   int64
	writeErr    error
}

func (w *auditCountingResponseWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.statusCode = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *auditCountingResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.statusCode = http.StatusOK
		w.wroteHeader = true
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytesSent += int64(n)
	if err != nil && w.writeErr == nil {
		w.writeErr = err
	}
	return n, err
}

func (w *auditCountingResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// buildSanitizedSettingsPatchDiff 为 POST /api/settings 构造脱敏字段差异白名单：
// 绝不记录 WebDAV/R2/备份密码与代理口令，敏感字段折叠为 {"changed": true}。
func buildSanitizedSettingsPatchDiff(patch map[string]any, ipUpdate parsedIPPolicyUpdate) map[string]any {
	diff := make(map[string]any)
	filtered := config.FilterSettingsPatch(patch)
	keys := make([]string, 0, len(filtered))
	for k := range filtered {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		val := filtered[k]
		switch k {
		case "proxy", "fallback_proxy":
			if s, ok := val.(string); ok {
				diff[k] = proxy.MaskProxyCredentials(strings.TrimSpace(s))
			} else {
				diff[k] = map[string]any{"changed": true}
			}
		case "proxy_runtime":
			diff[k] = sanitizeSettingsRuntimeValue(val)
		case "image_storage":
			diff[k] = sanitizeSettingsImageStorageValue(val)
		case "backup":
			diff[k] = sanitizeSettingsBackupValue(val)
		default:
			diff[k] = ops.SanitizeMap(map[string]any{"v": val})["v"]
		}
	}
	if ipUpdate.HasAllow {
		diff["ip_allow"] = nonNilStrings(ipUpdate.Allow)
	}
	if ipUpdate.HasDeny {
		diff["ip_deny"] = nonNilStrings(ipUpdate.Deny)
	}
	if ipUpdate.HasTrustedProxies {
		diff["trusted_proxies"] = nonNilStrings(ipUpdate.TrustedProxies)
	}
	return diff
}

func sanitizeSettingsRuntimeValue(raw any) any {
	m, ok := raw.(map[string]any)
	if !ok {
		return map[string]any{"changed": true}
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if s, isStr := v.(string); isStr {
			out[k] = proxy.MaskProxyCredentials(s)
		} else {
			out[k] = v
		}
	}
	return ops.SanitizeDiff(out)
}

func sanitizeSettingsImageStorageValue(raw any) any {
	m, ok := raw.(map[string]any)
	if !ok {
		return map[string]any{"changed": true}
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		switch k {
		case "nodes":
			arr, isArr := v.([]any)
			if !isArr {
				out[k] = map[string]any{"changed": true}
				continue
			}
			nodes := make([]map[string]any, 0, len(arr))
			for _, item := range arr {
				nm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				safeNode := map[string]any{
					"id":        cleanString(nm["id"]),
					"name":      cleanString(nm["name"]),
					"url":       sanitizeProxyAuditURL(cleanString(nm["url"])),
					"root_path": cleanString(nm["root_path"]),
					"enabled":   bodyBool(nm["enabled"], true),
				}
				if pw := cleanString(nm["password"]); pw != "" && pw != config.SecretSentinel && pw != "[REDACTED]" {
					safeNode["password"] = map[string]any{"changed": true}
				}
				nodes = append(nodes, safeNode)
			}
			out[k] = nodes
		default:
			out[k] = v
		}
	}
	return ops.SanitizeDiff(out)
}

func sanitizeSettingsBackupValue(raw any) any {
	m, ok := raw.(map[string]any)
	if !ok {
		return map[string]any{"changed": true}
	}
	return ops.SanitizeDiff(m)
}

func buildSettingsChangedKeysSummary(patch map[string]any, ipUpdate parsedIPPolicyUpdate) []string {
	seen := map[string]bool{}
	keys := make([]string, 0)
	for k := range config.FilterSettingsPatch(patch) {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	if ipUpdate.HasAllow || ipUpdate.HasDeny {
		if !seen["ip_access"] {
			seen["ip_access"] = true
			keys = append(keys, "ip_access")
		}
	}
	if ipUpdate.HasTrustedProxies {
		if !seen["trusted_proxies"] {
			seen["trusted_proxies"] = true
			keys = append(keys, "trusted_proxies")
		}
	}
	sort.Strings(keys)
	return keys
}

func classifyErrAuditStatus(err error) (status, reasonCode string) {
	if err == nil {
		return ops.OpStatusSucceeded, ""
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ops.OpStatusFailed, "cancelled"
	}
	return ops.OpStatusFailed, "operation_failed"
}

func sanitizeProxyAuditURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return ops.SanitizeText(proxy.MaskProxyCredentials(trimmed), 256)
}

func formatAuditChangedFieldsSummary(prefix string, keys []string) string {
	if len(keys) == 0 {
		return prefix
	}
	if len(keys) > 6 {
		return fmt.Sprintf("%s（%s 等 %d 项）", prefix, strings.Join(keys[:6], ", "), len(keys))
	}
	return fmt.Sprintf("%s（%s）", prefix, strings.Join(keys, ", "))
}

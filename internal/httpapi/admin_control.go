package httpapi

import (
	"net/http"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/protocol"
)

// 本文件实现 admin-only 只读控制面状态观测端点 GET /api/admin/control/status。
// 它只读取 control.Manager.Status() 的安全投影：
//   - 不获取写 permit（不调用 WithWrite / OwnedWriter / 任何 domain writer）；
//   - 不创建或修改任何文件（不含 owner 状态、停止证明 marker、data/ 业务文件）；
//   - 不续租（不调用 RenewLease）、不推进 generation、不移动回滚窗口；
//   - 默认启动（owner inactive/python + flag off）零副作用。
//
// 响应只含非敏感观测字段：domain / owner / state / generation / snapshot / flag /
// can_write / stop_proof / lease / rollback_deadline / degraded 布尔与 updated_at。
// 绝不含 secret、原始磁盘路径、请求体或 credential。degraded 只投影布尔标志，
// 不返回底层错误文本（错误文本可能携带 owner 状态文件路径）。
//
// 错误使用非 /v1 FastAPI `{"detail":{"error","code"}}` envelope：缺失/无效 admin 401、
// 普通 user 403、非 GET 405、控制面未装配 503。

// handleAdminControlStatus 处理 GET /api/admin/control/status。
func (s *Server) handleAdminControlStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeControlError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "Method Not Allowed")
		return
	}
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		code := "authentication_error"
		if err.Status == http.StatusForbidden {
			code = "permission_error"
		}
		message := protocol.MessageFromDetail(err.Detail)
		if message == "" {
			message = "authentication failed"
		}
		s.writeControlError(w, r, err.Status, code, message)
		return
	}
	if s.Control == nil {
		s.writeControlError(w, r, http.StatusServiceUnavailable, "control_unavailable", "control plane not configured")
		return
	}
	report := s.Control.Status()
	domains := make([]map[string]any, 0, len(report.Domains))
	for _, ds := range report.Domains {
		domains = append(domains, controlDomainStatusPayload(ds))
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"domains": domains})
}

// writeControlError 输出非 /v1 FastAPI `{"detail": {"error": message, "code": code}}`
// envelope，与 C5 写路由的错误 envelope 保持一致。
func (s *Server) writeControlError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{
		"detail": map[string]any{"error": message, "code": code},
	})
}

// controlDomainStatusPayload 把 control.DomainStatus 投影为对外安全 JSON。
// stop_proof_valid 表示停止证明 gate 是否放行（valid，或 permissive 未安装提供者时
// 视为通过）；degraded 只投影布尔，不返回可能携带文件路径的底层错误文本。
func controlDomainStatusPayload(ds control.DomainStatus) map[string]any {
	payload := map[string]any{
		"domain":            ds.Domain,
		"state":             string(ds.State),
		"owner":             ds.Owner,
		"generation":        ds.Generation,
		"old_stopped":       ds.OldStopped,
		"snapshot_done":     ds.SnapshotDone,
		"flag_enabled":      ds.FlagEnabled,
		"can_write":         ds.CanWrite,
		"stop_proof":        string(ds.StopProof),
		"stop_proof_valid":  ds.StopProof == control.StopProofValid || ds.StopProof == control.StopProofPermissive,
		"process_lock":      ds.ProcessLock,
		"lease_ttl_seconds": ds.LeaseTTLSeconds,
		"lease_expired":     ds.LeaseExpired,
		"degraded":          ds.Degraded != "",
		"updated_at":        ds.UpdatedAt,
	}
	if ds.SnapshotID != "" {
		payload["snapshot_id"] = ds.SnapshotID
	}
	if !ds.LeaseExpiresAt.IsZero() {
		payload["lease_expires_at"] = ds.LeaseExpiresAt
	}
	if !ds.RollbackDeadline.IsZero() {
		payload["rollback_deadline"] = ds.RollbackDeadline
	}
	return payload
}

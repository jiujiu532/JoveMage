package httpapi

// 本文件实现 Track A quota/freshness/probe 的 HTTP 切片：POST /api/accounts/probe。
//
// 语义对齐账号池额度探活刷新：
//   - 仅管理员会话 Cookie + CSRF/同源校验；非 /v1 错误使用 detail envelope。
//   - owner gate：control.Manager.WithWrite(control.DomainAccounts, ...)，
//     Control 未装配 / owner 未 active+go / flag 关闭时返回 503 write_not_enabled；
//     ProbeRefresher 未装配时同样 503 write_not_enabled。
//   - malformed JSON 即使 flag 关闭也返回 400（先 RequireAdmin、再解析 body）。
//   - 成功后返回 Python 兼容的 freshness/metrics 投影 + 四态计数 + generation meta。
//
// 本切片不访问真实上游（ProbeRefresher.ProbeFor 由测试注入 fake transport），
// 不触发任务执行或持久化任务记录。

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// handleAPIAccountProbe 处理 POST /api/accounts/probe。
func (s *Server) handleAPIAccountProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	opts, parseErr := parseAccountProbeBody(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "accounts", "account_probe_legacy", "account", "", "同步额度探活", "invalid_request", "账号探活请求格式错误")
		s.writeAccountsError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if !s.probeWriteReady(w, r) {
		return
	}
	scopeLabel := "全池抽样探活"
	if opts.SourceType != "" {
		scopeLabel = "渠道探活:" + opts.SourceType
	}
	auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
		Module:      "accounts",
		Action:      "account_probe_legacy",
		TargetType:  "account",
		TargetLabel: scopeLabel,
		ScopeKind:   ops.ScopeKindFilter,
		Scope: map[string]any{
			"source_type": opts.SourceType,
			"batch_size":  opts.BatchSize,
		},
		Summary: "执行账号额度探活（" + scopeLabel + "）",
	})
	if !auditOK {
		return
	}
	// 网络探活在持久写锁之外执行；只有最终 JSON 提交进入短写窗口。
	plan, planErr := s.ProbeRefresher.PlanProbe(r.Context(), opts)
	if planErr != nil {
		st, code := classifyAccountWriteErr(planErr)
		auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
			Status:     st,
			ReasonCode: code,
			Summary:    "账号额度探活失败",
		})
		s.writeAccountsUpdateError(w, r, planErr)
		return
	}
	result, commitErr := s.ProbeRefresher.Commit(r.Context(), plan)
	if commitErr != nil {
		st, code := classifyAccountWriteErr(commitErr)
		auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
			Status:     st,
			ReasonCode: code,
			Summary:    "账号额度探活落库失败",
		})
		s.writeAccountsUpdateError(w, r, commitErr)
		return
	}
	finStatus := ops.OpStatusSucceeded
	finReason := ""
	if len(result.Errors) > 0 {
		if result.Refreshed > 0 || result.Probed.OK > 0 {
			finStatus = ops.OpStatusPartial
			finReason = "partial_probe_errors"
		} else {
			finStatus = ops.OpStatusFailed
			finReason = "probe_errors"
		}
	}
	auditSess.Finalize(w, r, ops.FinalizeSyncInput{
		Status:     finStatus,
		ReasonCode: finReason,
		Diff: map[string]any{
			"refreshed":   result.Refreshed,
			"ok":          result.Probed.OK,
			"exhausted":   result.Probed.Exhausted,
			"invalid":     result.Probed.Invalid,
			"unreachable": result.Probed.Unreachable,
			"error_count": len(result.Errors),
		},
		Summary: fmt.Sprintf("账号额度探活完成：刷新 %d，成功 %d，异常 %d", result.Refreshed, result.Probed.OK, len(result.Errors)),
	})
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, probeRefreshPayload(result))
}

// probeWriteReady 校验探活入口可用的前提；不满足时写出错误并返回 false。
func (s *Server) probeWriteReady(w http.ResponseWriter, r *http.Request) bool {
	if s == nil || s.ProbeRefresher == nil {
		if s != nil && s.domainNotReady(storage.DomainAccounts) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainAccounts)
			return false
		}
		s.writeAccountsError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"账号探活刷新未启用：ProbeRefresher 未装配", nil)
		return false
	}
	return true
}

// parseAccountProbeBody 解析 POST /api/accounts/probe 的可选入参
// {source_type?, batch_size?}；空 body 等价于零值 opts。
func parseAccountProbeBody(r *http.Request) (accounts.ProbeOptions, error) {
	var opts accounts.ProbeOptions
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return opts, fmt.Errorf("读取请求体失败：%v", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return opts, nil
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(body, &raw); err != nil || raw == nil {
		return opts, fmt.Errorf("请求体必须是 JSON 对象")
	}
	if value, ok := raw["source_type"]; ok && value != nil {
		text, isString := value.(string)
		if !isString {
			return opts, fmt.Errorf("source_type 必须是字符串")
		}
		opts.SourceType = strings.TrimSpace(text)
	}
	if value, ok := raw["batch_size"]; ok && value != nil {
		n, err := strictIntField(raw, "batch_size")
		if err != nil {
			return opts, err
		}
		opts.BatchSize = n
	}
	return opts, nil
}

// probeRefreshPayload 把 ProbeRefreshResult 投影为 Python 兼容的摘要响应。
func probeRefreshPayload(result accounts.ProbeRefreshResult) map[string]any {
	payload := map[string]any{
		"current_quota":          result.CurrentQuota,
		"current_available":      result.CurrentAvailable,
		"estimated_quota":        result.EstimatedQuota,
		"estimated_available":    result.EstimatedAvailable,
		"unconfirmed_available":  result.UnconfirmedAvailable,
		"unknown_quota_count":    result.UnknownQuotaCount,
		"pool_freshness_seconds": result.FreshnessSeconds,
		"pool_refreshed":         result.Refreshed,
		"pool_refresh_errors":    stringSliceOrEmpty(result.Errors),
		"probed": map[string]any{
			"ok":          result.Probed.OK,
			"exhausted":   result.Probed.Exhausted,
			"invalid":     result.Probed.Invalid,
			"unreachable": result.Probed.Unreachable,
		},
		"generation":          result.Generation,
		"current_generation":  result.CurrentGeneration,
		"previous_generation": result.PreviousGeneration,
		"degraded":            result.Degraded,
	}
	if result.LastCheckedAt != nil {
		payload["pool_last_checked_at"] = result.LastCheckedAt.UTC().Format(time.RFC3339Nano)
	} else {
		payload["pool_last_checked_at"] = nil
	}
	return payload
}

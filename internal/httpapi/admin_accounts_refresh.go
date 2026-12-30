package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

type accountRefreshRequest struct {
	AccountID  string
	AccountIDs []string
	SourceType string
}

// handleAPIAccountRefresh 处理 POST /api/accounts/refresh，仅面向单管理员会话触发已有账号单飞授权/会话续期（R1 / R5）：
//   - 严禁注册新账号或自动补号；
//   - 支持单个 account_id、指定 account_ids 列表或按 source_type 筛选当前池内非禁用已有账号；
//   - 响应只返回脱敏后的不透明 account_id 与状态统计，绝不回显任何 token/cookie/proxy 原值。
func (s *Server) handleAPIAccountRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	reqBody, parseErr := parseAccountRefreshBody(r)
	if parseErr != nil {
		s.writeAccountsError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if s == nil || s.TokenRefresher == nil || s.TokenRefresher.Pool == nil {
		if s != nil && s.domainNotReady(storage.DomainAccounts) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainAccounts)
			return
		}
		s.writeAccountsError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"账号授权续期未启用：TokenRefresher 未装配", nil)
		return
	}

	var (
		results []accounts.SingleRefreshResult
		err     error
	)
	switch {
	case reqBody.AccountID != "":
		var single accounts.SingleRefreshResult
		single, err = s.TokenRefresher.RefreshAccountByStrictID(r.Context(), reqBody.AccountID)
		if err == nil {
			results = []accounts.SingleRefreshResult{single}
		}
	case len(reqBody.AccountIDs) > 0:
		results, err = s.TokenRefresher.RefreshBatchByStrictID(r.Context(), reqBody.AccountIDs)
	case reqBody.SourceType != "":
		if !accounts.IsValidAccountSourceType(reqBody.SourceType) && !accounts.IsRetainedChannelID(reqBody.SourceType) {
			s.writeAccountsError(w, r, http.StatusBadRequest, "invalid_request", "不支持的渠道或账号来源类型", nil)
			return
		}
		snaps := s.TokenRefresher.Pool.AllSnapshots()
		targets := make([]string, 0, len(snaps))
		want := strings.ToLower(reqBody.SourceType)
		for _, snap := range snaps {
			if accounts.IsDisabledAccount(snap) {
				continue
			}
			if strings.ToLower(snap.SourceType) == want || accounts.MatchesChannel(snap.SourceType, snap.ChannelID, want) {
				if id := snap.Identity(); id != "" {
					targets = append(targets, id)
				}
			}
		}
		if len(targets) > 0 {
			results, err = s.TokenRefresher.RefreshBatch(r.Context(), targets)
		}
	default:
		results, err = s.TokenRefresher.RefreshBatch(r.Context(), nil)
	}
	if err != nil {
		s.writeAccountsUpdateError(w, r, err)
		return
	}

	var updatedCount, skippedCount, conflictCount, invalidatedCount, tempErrCount int
	items := make([]map[string]any, 0, len(results))
	for _, res := range results {
		switch res.Outcome {
		case accounts.RefreshOutcomeUpdated:
			updatedCount++
		case accounts.RefreshOutcomeSkipped:
			skippedCount++
		case accounts.RefreshOutcomeConflict:
			conflictCount++
		case accounts.RefreshOutcomeInvalidated:
			invalidatedCount++
		case accounts.RefreshOutcomeTemporaryError:
			tempErrCount++
		}
		item := map[string]any{
			"account_id": res.AccountID,
			"outcome":    string(res.Outcome),
		}
		if res.Shared {
			item["shared"] = true
		}
		if res.Generation > 0 {
			item["generation"] = res.Generation
		}
		if res.Reason != "" {
			item["reason"] = res.Reason
		}
		items = append(items, item)
	}

	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"status":          "success",
		"total":           len(items),
		"updated":         updatedCount,
		"skipped":         skippedCount,
		"conflict":        conflictCount,
		"invalidated":     invalidatedCount,
		"temporary_error": tempErrCount,
		"results":         items,
	})
}

func parseAccountRefreshBody(r *http.Request) (accountRefreshRequest, error) {
	var out accountRefreshRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return out, fmt.Errorf("读取请求体失败：%v", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return out, nil
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(body, &raw); err != nil || raw == nil {
		return out, fmt.Errorf("请求体必须是 JSON 对象")
	}

	rawAccountID, hasAccountIDKey := raw["account_id"]
	if hasAccountIDKey && rawAccountID != nil {
		s, isStr := rawAccountID.(string)
		if !isStr {
			return out, fmt.Errorf("account_id 必须是字符串")
		}
		out.AccountID = strings.TrimSpace(s)
		if out.AccountID == "" {
			return out, fmt.Errorf("account_id 不能为空")
		}
	}

	rawSourceType, hasSourceTypeKey := raw["source_type"]
	if hasSourceTypeKey && rawSourceType != nil {
		s, isStr := rawSourceType.(string)
		if !isStr {
			return out, fmt.Errorf("source_type 必须是字符串")
		}
		out.SourceType = strings.TrimSpace(s)
		if out.SourceType == "" {
			return out, fmt.Errorf("source_type 不能为空")
		}
	}

	rawAccountIDs, hasAccountIDsKey := raw["account_ids"]
	if hasAccountIDsKey && rawAccountIDs != nil {
		arr, isArr := rawAccountIDs.([]any)
		if !isArr {
			return out, fmt.Errorf("account_ids 必须是字符串数组")
		}
		ids := make([]string, 0, len(arr))
		for _, item := range arr {
			s, isStr := item.(string)
			if !isStr {
				return out, fmt.Errorf("account_ids 元素必须是字符串")
			}
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				ids = append(ids, trimmed)
			}
		}
		ids = uniqueStrings(ids)
		if len(ids) == 0 {
			return out, fmt.Errorf("account_ids 不能为空")
		}
		out.AccountIDs = ids
	}

	targetKinds := 0
	if out.AccountID != "" {
		targetKinds++
	}
	if len(out.AccountIDs) > 0 {
		targetKinds++
	}
	if out.SourceType != "" {
		targetKinds++
	}
	if targetKinds > 1 {
		return out, fmt.Errorf("account_id、account_ids 与 source_type 不能同时传入")
	}
	// 若前端显式传入了任一目标字段但解析为空（例如 {"account_ids": null} / {"account_id": null}），
	// 严禁静默扩大为全池续期。
	if targetKinds == 0 && (hasAccountIDKey || hasAccountIDsKey || hasSourceTypeKey) {
		return out, fmt.Errorf("续期目标参数不能为空")
	}
	return out, nil
}

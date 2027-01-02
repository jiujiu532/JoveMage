package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// MediaSyncController 是管理端操控 P4 WebDAV 持久化补传队列、手动历史同步与远端复核的窄端口。
type MediaSyncController interface {
	StartHistorySync(ctx context.Context, nodeID string) (media.HistorySyncResult, error)
	GetSyncStatus(ctx context.Context, batchID string) (media.MediaSyncStatusSummary, error)
	ListSyncJobs(ctx context.Context, filter media.SyncJobsFilter) (media.SyncJobsPage, error)
	RetryFailedJobs(ctx context.Context, jobIDs []string) (int64, error)
	RetryFailedByRels(ctx context.Context, rels []string) (int64, error)
	ResumePausedJobsForNode(ctx context.Context, nodeID string) (int64, error)
	ReconcileRemoteReplicas(ctx context.Context, nodeID string) (media.RemoteReconcileResult, error)
}

// MediaRetentionController 是管理端按需触发或观测 P4 三通道独立保留期清理的窄端口。
type MediaRetentionController interface {
	RunOnce(ctx context.Context) (media.RetentionRunReport, error)
}

func (s *Server) mediaSync() MediaSyncController {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	ctrl := s.MediaSync
	s.runtimeMu.RUnlock()
	return ctrl
}

func (s *Server) mediaRetention() MediaRetentionController {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	ctrl := s.MediaRetention
	s.runtimeMu.RUnlock()
	return ctrl
}

func (s *Server) remoteStorage() media.RemoteStorageClient {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	rc := s.RemoteStorage
	m := s.Media
	s.runtimeMu.RUnlock()
	if rc != nil {
		return rc
	}
	if m != nil && m.Replicas != nil {
		return m.Replicas.Remote()
	}
	return nil
}

// decodeOptionalStrictAdminJSON 严格解码可选的管理端 JSON 对象请求体：
// 空体（或仅空白）等价于 {}；非空体必须为单个合法 JSON 对象，禁止未知字段、null、数组、标量、尾随 token 与超限体。
func decodeOptionalStrictAdminJSON(r *http.Request, limit int64, dst any) error {
	if r == nil || r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return errors.New("读取请求体失败")
	}
	if int64(len(raw)) > limit {
		return errors.New("请求体超过大小限制")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] != '{' {
		return errors.New("请求体必须是 JSON 对象")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("请求体格式错误：%s", ops.SanitizeText(err.Error(), 200))
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("请求体只能包含单个 JSON 对象")
	}
	return nil
}

// parseRetryStringList 严格解析重试请求中的可选字符串数组字段：
// 字段省略（len == 0）返回 (nil, false, nil)；显式传 null、非数组、空数组 []、非字符串元素、空白字符串或含控制字符一律拒绝。
func parseRetryStringList(raw json.RawMessage, field string) ([]string, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, true, fmt.Errorf("%s 必须是非空字符串数组", field)
	}
	var rawItems []json.RawMessage
	if err := json.Unmarshal(trimmed, &rawItems); err != nil {
		return nil, true, fmt.Errorf("%s 必须是非空字符串数组", field)
	}
	if len(rawItems) == 0 {
		return nil, true, fmt.Errorf("%s 不能为空数组", field)
	}
	out := make([]string, 0, len(rawItems))
	for _, itemRaw := range rawItems {
		itemTrimmed := bytes.TrimSpace(itemRaw)
		if len(itemTrimmed) == 0 || itemTrimmed[0] != '"' {
			return nil, true, fmt.Errorf("%s 必须是非空字符串数组", field)
		}
		var val string
		if err := json.Unmarshal(itemTrimmed, &val); err != nil {
			return nil, true, fmt.Errorf("%s 必须是非空字符串数组", field)
		}
		if hasControlChars(val) {
			return nil, true, fmt.Errorf("%s 不能包含控制字符", field)
		}
		if strings.TrimSpace(val) == "" {
			return nil, true, fmt.Errorf("%s 不能包含空字符串", field)
		}
		out = append(out, val)
	}
	return out, true, nil
}

// handleAPIStorageWebDAVTest 处理 POST /api/storage/webdav/test：
// 仅执行只读连通性与根目录存在性探测，绝不改变默认写入节点、绝不触发历史图片上传，响应严格脱敏。
func (s *Server) handleAPIStorageWebDAVTest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	remote := s.remoteStorage()
	if remote == nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{
				"error": "WebDAV 客户端尚未装配",
				"code":  "webdav_client_unavailable",
			},
		})
		return
	}

	rejectWebDAVTest := func(code, msg, targetID, targetLabel string) {
		s.recordRejectedSyncAudit(r, identity, "storage", "webdav_test", "webdav_node", targetID, targetLabel, code, "WebDAV 连通性测试参数校验未通过")
		protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
			"detail": map[string]any{"error": msg, "code": code},
		})
	}

	var req struct {
		NodeID   string  `json:"node_id"`
		URL      string  `json:"url"`
		RootPath *string `json:"root_path"`
		Username *string `json:"username"`
		Password string  `json:"password"`
	}
	if err := decodeOptionalStrictAdminJSON(r, 256<<10, &req); err != nil {
		rejectWebDAVTest("invalid_request", err.Error(), "", "")
		return
	}

	// 严格校验各输入字段的 rune 上限与控制字符（先于 TrimSpace，拒绝首尾 \r/\n/\t 注入，超限/非法一律 400 且 0 出站）。
	if hasControlChars(req.NodeID) || utf8.RuneCountInString(req.NodeID) > 64 {
		rejectWebDAVTest("validation_error", "node_id 长度不能超过 64 且不能包含控制字符", "", "")
		return
	}
	nodeID := strings.TrimSpace(req.NodeID)
	if hasControlChars(req.URL) || utf8.RuneCountInString(req.URL) > 1024 {
		rejectWebDAVTest("validation_error", "url 长度不能超过 1024 且不能包含控制字符", nodeID, nodeID)
		return
	}
	rawURL := strings.TrimSpace(req.URL)
	safeAuditTarget := firstNonEmptyAuditStr(nodeID, sanitizeProxyAuditURL(rawURL))
	if req.RootPath != nil && (hasControlChars(*req.RootPath) || utf8.RuneCountInString(*req.RootPath) > 512) {
		rejectWebDAVTest("validation_error", "root_path 长度不能超过 512 且不能包含控制字符", safeAuditTarget, safeAuditTarget)
		return
	}
	if req.Username != nil && (hasControlChars(*req.Username) || utf8.RuneCountInString(*req.Username) > 256) {
		rejectWebDAVTest("validation_error", "username 长度不能超过 256 且不能包含控制字符", safeAuditTarget, safeAuditTarget)
		return
	}
	if hasControlChars(req.Password) || utf8.RuneCountInString(req.Password) > 1024 {
		rejectWebDAVTest("validation_error", "password 长度不能超过 1024 且不能包含控制字符", safeAuditTarget, safeAuditTarget)
		return
	}
	rawPassword := strings.TrimSpace(req.Password)
	passwordBlankOrSentinel := rawPassword == "" || rawPassword == config.SecretSentinel || rawPassword == "[REDACTED]"

	var username string
	if req.Username != nil {
		username = strings.TrimSpace(*req.Username)
	}

	var rootPath string
	if req.RootPath != nil {
		rawRootPath := *req.RootPath
		// 对显式传入的 root_path 做严格校验（不再静默将反斜杠替换为斜杠）。
		if strings.TrimSpace(rawRootPath) != "" || strings.ContainsAny(rawRootPath, "\\\x00\r\n?#") {
			if err := config.ValidateWebDAVRootPath(rawRootPath); err != nil {
				rejectWebDAVTest("validation_error", err.Error(), safeAuditTarget, safeAuditTarget)
				return
			}
		}
		rootPath = strings.Trim(strings.TrimSpace(rawRootPath), "/")
		if rootPath == "" {
			rootPath = config.DefaultWebDAVRootPath
		}
	}

	var parsedReqURL *url.URL
	if rawURL != "" {
		if err := config.ValidateWebDAVNodeURL(rawURL); err != nil {
			rejectWebDAVTest("validation_error", err.Error(), safeAuditTarget, safeAuditTarget)
			return
		}
		var parseErr error
		parsedReqURL, parseErr = url.Parse(rawURL)
		if parseErr != nil {
			rejectWebDAVTest("validation_error", "WebDAV 节点 URL 格式无效", safeAuditTarget, safeAuditTarget)
			return
		}
	}

	targetURL := strings.TrimRight(rawURL, "/")
	password := rawPassword
	if passwordBlankOrSentinel {
		password = ""
	}

	// 若指定了已保存节点 ID：
	//   - 未传 req.URL 或 req.URL 与已保存节点 URL 严格同源时，仅在服务端内存借用已保存密码（绝不回显）；
	//   - username / root_path 仅在请求未显式携带（nil）时回退已保存节点值，显式传 "" 则按清空/默认根目录测试；
	//   - 若 req.URL 与已保存节点 URL 不同源且未显式提供非空明文新密码，立即 400 拒绝且 0 出站，杜绝跨源借用密码。
	if cfg := s.config(); cfg != nil && nodeID != "" {
		if savedNode, ok := cfg.ImageStorageConfig().NodeByID(nodeID); ok {
			if rawURL == "" {
				targetURL = strings.TrimRight(strings.TrimSpace(savedNode.URL), "/")
				if req.RootPath == nil {
					rootPath = savedNode.RootPath
				}
				if req.Username == nil {
					username = savedNode.Username
				}
				if passwordBlankOrSentinel {
					password = savedNode.Password
				}
			} else {
				parsedSavedURL, savedParseErr := url.Parse(strings.TrimSpace(savedNode.URL))
				if savedParseErr == nil && isSameHTTPOrigin(parsedReqURL, parsedSavedURL) {
					if req.RootPath == nil {
						rootPath = savedNode.RootPath
					}
					if req.Username == nil {
						username = savedNode.Username
					}
					if passwordBlankOrSentinel {
						password = savedNode.Password
					}
				} else if passwordBlankOrSentinel {
					rejectWebDAVTest("validation_error", "修改节点地址后请重新输入 WebDAV 密码", safeAuditTarget, safeAuditTarget)
					return
				}
			}
		}
	}
	if rootPath == "" {
		rootPath = config.DefaultWebDAVRootPath
	}

	if targetURL == "" {
		rejectWebDAVTest("validation_error", "请填写 WebDAV 节点 URL", safeAuditTarget, safeAuditTarget)
		return
	}
	if err := config.ValidateWebDAVNodeURL(targetURL); err != nil {
		rejectWebDAVTest("validation_error", err.Error(), safeAuditTarget, safeAuditTarget)
		return
	}
	if err := config.ValidateWebDAVRootPath(rootPath); err != nil {
		rejectWebDAVTest("validation_error", err.Error(), safeAuditTarget, safeAuditTarget)
		return
	}

	safeTargetURL := sanitizeProxyAuditURL(targetURL)
	auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
		Module:      "storage",
		Action:      "webdav_test",
		TargetType:  "webdav_node",
		TargetID:    firstNonEmptyAuditStr(nodeID, safeTargetURL),
		TargetLabel: firstNonEmptyAuditStr(nodeID, safeTargetURL),
		ScopeKind:   ops.ScopeKindSingle,
		Scope: map[string]any{
			"node_id":   nodeID,
			"url":       safeTargetURL,
			"root_path": rootPath,
		},
		Summary: "测试 WebDAV 节点连通性 " + firstNonEmptyAuditStr(nodeID, safeTargetURL),
	})
	if !auditOK {
		return
	}

	testNode := media.RemoteNode{
		ID:       nodeID,
		URL:      targetURL,
		RootPath: rootPath,
		Username: username,
		Password: password,
		Enabled:  true, // 仅限本次只读连通测试，不改变持久化启用状态。
	}
	testCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	res, testErr := remote.TestConnection(testCtx, testNode)
	if testErr != nil {
		msg := media.SanitizeRemoteError(testErr, testNode)
		if msg == "" {
			msg = "WebDAV 连接测试失败"
		}
		auditSess.Finalize(w, r, ops.FinalizeSyncInput{
			Status:     ops.OpStatusFailed,
			ReasonCode: "webdav_test_failed",
			Diff: map[string]any{
				"ok":          false,
				"status_code": res.StatusCode,
				"root_exists": res.RootExists,
				"latency_ms":  res.LatencyMs,
			},
			Summary: "WebDAV 连通性测试失败",
		})
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
			"ok":          false,
			"status_code": res.StatusCode,
			"root_exists": res.RootExists,
			"latency_ms":  res.LatencyMs,
			"message":     msg,
		})
		return
	}
	msg := strings.TrimSpace(res.Message)
	if !res.OK && msg != "" {
		msg = media.SanitizeRemoteError(errors.New(msg), testNode)
	}
	if msg == "" {
		if res.OK {
			msg = "WebDAV 连接测试成功"
		} else {
			msg = "WebDAV 连接测试未通过"
		}
	}
	finStatus := ops.OpStatusSucceeded
	finReason := ""
	if !res.OK {
		finStatus = ops.OpStatusFailed
		finReason = "webdav_unreachable"
	}
	auditSess.Finalize(w, r, ops.FinalizeSyncInput{
		Status:     finStatus,
		ReasonCode: finReason,
		Diff: map[string]any{
			"ok":          res.OK,
			"status_code": res.StatusCode,
			"root_exists": res.RootExists,
			"latency_ms":  res.LatencyMs,
		},
		Summary: msg,
	})
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"ok":          res.OK,
		"status_code": res.StatusCode,
		"root_exists": res.RootExists,
		"latency_ms":  res.LatencyMs,
		"message":     msg,
	})
}

// handleAPIMediaSyncStatus 处理 GET|HEAD /api/images/sync/status（支持可选 ?batch_id=...）。
func (s *Server) handleAPIMediaSyncStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	syncCtrl := s.mediaSync()
	if syncCtrl == nil {
		if s.domainNotReady(storage.DomainGallery) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainGallery)
			return
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
			"paused":               false,
			"total":                0,
			"pending":              0,
			"running":              0,
			"cleanup_staging":      0,
			"succeeded":            0,
			"failed":               0,
			"paused_node_disabled": 0,
			"active_batch_id":      "",
			"batch_total":          0,
			"batch_succeeded":      0,
			"batch_failed":         0,
			"batch_pending":        0,
			"recent_errors":        []any{},
		})
		return
	}

	batchID := strings.TrimSpace(r.URL.Query().Get("batch_id"))
	summary, err := syncCtrl.GetSyncStatus(r.Context(), batchID)
	if err != nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{
				"error": "读取同步队列状态失败，请稍后重试",
				"code":  "media_sync_status_failed",
			},
		})
		return
	}

	recentErrors := make([]map[string]any, 0, len(summary.FailedJobs))
	for _, item := range summary.FailedJobs {
		recentErrors = append(recentErrors, map[string]any{
			"job_id":       item.JobID,
			"rel":          item.Rel,
			"node_id":      item.NodeID,
			"source_kind":  item.SourceKind,
			"batch_id":     item.BatchID,
			"status":       item.Status,
			"attempts":     item.Attempts,
			"max_attempts": item.MaxAttempts,
			"last_error":   item.LastError,
			"updated_at":   item.UpdatedAtS,
		})
	}

	activeBatchID := ""
	var batchTotal, batchSucceeded, batchFailed, batchPending int64
	if summary.Batch != nil {
		activeBatchID = summary.Batch.BatchID
		batchTotal = summary.Batch.Total
		batchSucceeded = summary.Batch.Succeeded
		batchFailed = summary.Batch.Failed
		batchPending = summary.Batch.Pending + summary.Batch.Running + summary.Batch.CleanupStaging + summary.Batch.PausedNodeDisabled
	}

	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"paused":               summary.Paused,
		"total":                summary.Total,
		"pending":              summary.Pending,
		"running":              summary.Running,
		"cleanup_staging":      summary.CleanupStaging,
		"succeeded":            summary.Succeeded,
		"failed":               summary.Failed,
		"paused_node_disabled": summary.PausedNodeDisabled,
		"active_batch_id":      activeBatchID,
		"batch_total":          batchTotal,
		"batch_succeeded":      batchSucceeded,
		"batch_failed":         batchFailed,
		"batch_pending":        batchPending,
		"recent_errors":        recentErrors,
	})
}

var allowedMediaSyncJobsQueryParams = map[string]bool{
	"status":      true,
	"node_id":     true,
	"batch_id":    true,
	"rel":         true,
	"source_kind": true,
	"q":           true,
	"page":        true,
	"page_size":   true,
}

// handleAPIMediaSyncJobs 处理 GET|HEAD /api/images/sync/jobs：
// 按状态、节点、批次、相对路径、来源与关键字只读分页查询同步队列，严格拒绝未知/重复/非法查询参数，
// 返回完整状态分布汇总与最近 20 个非空批次的跨批统计，全响应携带 Cache-Control: no-store。
func (s *Server) handleAPIMediaSyncJobs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}

	filter, err := parseMediaSyncJobsQuery(r.URL.RawQuery)
	if err != nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
			"detail": map[string]any{
				"error": err.Error(),
				"code":  "invalid_request",
			},
		})
		return
	}

	syncCtrl := s.mediaSync()
	if syncCtrl == nil {
		if s.domainNotReady(storage.DomainGallery) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainGallery)
			return
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{
				"error": "同步队列引擎尚未装配",
				"code":  "media_sync_not_ready",
			},
		})
		return
	}

	page, err := syncCtrl.ListSyncJobs(r.Context(), filter)
	if err != nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{
				"error": "读取同步作业列表失败，请稍后重试",
				"code":  "media_sync_jobs_failed",
			},
		})
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, page)
}

func parseMediaSyncJobsQuery(rawQuery string) (media.SyncJobsFilter, error) {
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return media.SyncJobsFilter{}, errors.New("invalid query string encoding")
	}
	for k, vals := range query {
		if !allowedMediaSyncJobsQueryParams[k] {
			return media.SyncJobsFilter{}, fmt.Errorf("unsupported query parameter %q", k)
		}
		if len(vals) > 1 {
			return media.SyncJobsFilter{}, fmt.Errorf("duplicate query parameter %q", k)
		}
		// 先于 TrimSpace 校验原值控制字符，拒绝首尾 \r/\n/\t 与嵌入控制字符注入。
		if len(vals) == 1 && hasControlChars(vals[0]) {
			return media.SyncJobsFilter{}, fmt.Errorf("%s contains control characters", k)
		}
	}

	f := media.SyncJobsFilter{
		NodeID:     strings.TrimSpace(query.Get("node_id")),
		BatchID:    strings.TrimSpace(query.Get("batch_id")),
		Rel:        strings.TrimSpace(query.Get("rel")),
		SourceKind: strings.ToLower(strings.TrimSpace(query.Get("source_kind"))),
		Query:      strings.TrimSpace(query.Get("q")),
		Page:       1,
		PageSize:   media.DefaultSyncJobsPageSize,
	}

	if utf8.RuneCountInString(f.NodeID) > 64 || hasControlChars(f.NodeID) {
		return f, errors.New("node_id is invalid or exceeds max length 64")
	}
	if utf8.RuneCountInString(f.BatchID) > 128 || hasControlChars(f.BatchID) {
		return f, errors.New("batch_id is invalid or exceeds max length 128")
	}
	if utf8.RuneCountInString(f.Rel) > 512 || hasControlChars(f.Rel) {
		return f, errors.New("rel is invalid or exceeds max length 512")
	}
	if utf8.RuneCountInString(f.Query) > 128 || hasControlChars(f.Query) {
		return f, errors.New("q is invalid or exceeds max length 128")
	}
	if f.SourceKind != "" && f.SourceKind != storage.MediaSyncSourceLocal && f.SourceKind != storage.MediaSyncSourceStaging {
		return f, fmt.Errorf("invalid source_kind %q", f.SourceKind)
	}

	if rawStatus := strings.TrimSpace(query.Get("status")); rawStatus != "" {
		if utf8.RuneCountInString(rawStatus) > 128 || hasControlChars(rawStatus) {
			return f, errors.New("status is invalid or exceeds max length 128")
		}
		parts := strings.Split(rawStatus, ",")
		seen := make(map[string]struct{}, len(parts))
		statuses := make([]string, 0, len(parts))
		hasAll := false
		for _, part := range parts {
			norm := strings.ToLower(strings.TrimSpace(part))
			if norm == "" {
				return f, errors.New("status contains empty segment")
			}
			if norm == "all" {
				hasAll = true
				continue
			}
			switch norm {
			case storage.MediaSyncStatusPending,
				storage.MediaSyncStatusRunning,
				storage.MediaSyncStatusCleanupStaging,
				storage.MediaSyncStatusSucceeded,
				storage.MediaSyncStatusFailed,
				storage.MediaSyncStatusPausedNodeDisabled:
				if _, dup := seen[norm]; !dup {
					seen[norm] = struct{}{}
					statuses = append(statuses, norm)
				}
			default:
				return f, fmt.Errorf("invalid status %q", norm)
			}
		}
		if hasAll && (len(statuses) > 0 || len(parts) > 1) {
			return f, errors.New("status \"all\" cannot be combined with other statuses")
		}
		if !hasAll {
			f.Statuses = statuses
		}
	}

	if rawPage := strings.TrimSpace(query.Get("page")); rawPage != "" {
		n, err := strconv.Atoi(rawPage)
		if err != nil || n < 1 {
			return f, errors.New("page must be an integer >= 1")
		}
		f.Page = n
	}
	if rawSize := strings.TrimSpace(query.Get("page_size")); rawSize != "" {
		n, err := strconv.Atoi(rawSize)
		if err != nil || n < 1 || n > media.MaxSyncJobsPageSize {
			return f, fmt.Errorf("page_size must be an integer between 1 and %d", media.MaxSyncJobsPageSize)
		}
		f.PageSize = n
	}

	return f, nil
}

// handleAPIMediaSyncHistory 处理 POST /api/images/sync/history（Q1 手动触发历史图片分批同步至 WebDAV）。
func (s *Server) handleAPIMediaSyncHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	syncCtrl := s.mediaSync()
	if syncCtrl == nil {
		if s.domainNotReady(storage.DomainGallery) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainGallery)
			return
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{
				"error": "历史同步引擎尚未装配",
				"code":  "media_sync_not_ready",
			},
		})
		return
	}

	var req struct {
		NodeID string `json:"node_id"`
	}
	if err := decodeOptionalStrictAdminJSON(r, 64<<10, &req); err != nil {
		s.recordRejectedSyncAudit(r, identity, "storage", "storage_sync_history", "webdav_node", "", "手动历史补传", "invalid_request", "历史补传请求体非法")
		protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
			"detail": map[string]any{"error": err.Error(), "code": "invalid_request"},
		})
		return
	}
	if hasControlChars(req.NodeID) || utf8.RuneCountInString(req.NodeID) > 64 {
		s.recordRejectedSyncAudit(r, identity, "storage", "storage_sync_history", "webdav_node", "", "手动历史补传", "invalid_request", "历史补传 node_id 非法")
		protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
			"detail": map[string]any{"error": "node_id 长度不能超过 64 且不能包含控制字符", "code": "invalid_request"},
		})
		return
	}

	targetNodeID := strings.TrimSpace(req.NodeID)
	auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
		Module:      "storage",
		Action:      "storage_sync_history",
		TargetType:  "webdav_node",
		TargetID:    firstNonEmptyAuditStr(targetNodeID, "default"),
		TargetLabel: "手动历史补传 " + firstNonEmptyAuditStr(targetNodeID, "default"),
		ScopeKind:   ops.ScopeKindGlobal,
		Scope:       map[string]any{"node_id": targetNodeID},
		Summary:     "发起手动历史图片补传至 WebDAV",
	})
	if !auditOK {
		return
	}

	res, err := syncCtrl.StartHistorySync(r.Context(), targetNodeID)
	if err != nil {
		status := http.StatusServiceUnavailable
		code := "history_sync_failed"
		msg := "发起历史图片同步失败"
		auditStatus := ops.OpStatusFailed
		switch {
		case errors.Is(err, media.ErrRemoteNodeDisabled):
			status = http.StatusBadRequest
			code = "node_disabled"
			msg = "目标 WebDAV 节点当前已禁用，请先启用节点或选择其他已启用节点"
			auditStatus = ops.OpStatusRejected
		case errors.Is(err, media.ErrRemoteNodeNotFound), errors.Is(err, media.ErrRemoteNodeNotConfigured):
			status = http.StatusBadRequest
			code = "node_not_configured"
			msg = "请先配置并指定一个已启用的 WebDAV 目标节点"
			auditStatus = ops.OpStatusRejected
		}
		auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
			Status:     auditStatus,
			ReasonCode: code,
			Summary:    msg,
		})
		protocol.WriteJSONFor(w, r.Method, status, map[string]any{
			"detail": map[string]any{"error": msg, "code": code},
		})
		return
	}

	auditSess.Finalize(w, r, ops.FinalizeSyncInput{
		Status:      ops.OpStatusSucceeded,
		TargetID:    firstNonEmptyAuditStr(res.NodeID, targetNodeID, "default"),
		TargetLabel: "手动历史补传 " + firstNonEmptyAuditStr(res.NodeID, targetNodeID, "default"),
		Diff: map[string]any{
			"batch_id":               res.BatchID,
			"node_id":                res.NodeID,
			"scanned":                res.Scanned,
			"enqueued":               res.Enqueued,
			"skipped_already_synced": res.SkippedSynced,
			"skipped_already_queued": res.SkippedQueued,
			"skipped_no_local":       res.SkippedNoLocal,
			"skipped_unowned":        res.SkippedUnowned,
			"skipped_expired":        res.SkippedExpired,
			"skipped_other_node":     res.SkippedOtherNode,
		},
		Summary: fmt.Sprintf("手动历史补传入队完成（batch=%s，扫描 %d，入队 %d）", res.BatchID, res.Scanned, res.Enqueued),
	})

	resp := map[string]any{
		"ok":                     true,
		"batch_id":               res.BatchID,
		"node_id":                res.NodeID,
		"scanned":                res.Scanned,
		"enqueued":               res.Enqueued,
		"skipped_already_synced": res.SkippedSynced,
		"skipped_already_queued": res.SkippedQueued,
		"skipped_no_local":       res.SkippedNoLocal,
		"skipped_unowned":        res.SkippedUnowned,
		"skipped_expired":        res.SkippedExpired,
		"skipped_other_node":     res.SkippedOtherNode,
	}
	if opID := strings.TrimSpace(auditSess.OperationID()); opID != "" {
		resp["operation_id"] = opID
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, resp)
}

// handleAPIMediaSyncRetry 处理 POST /api/images/sync/retry（支持按 rels、job_ids 或全量重试失败补传任务）。
func (s *Server) handleAPIMediaSyncRetry(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	syncCtrl := s.mediaSync()
	if syncCtrl == nil {
		if s.domainNotReady(storage.DomainGallery) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainGallery)
			return
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{"error": "同步队列引擎尚未装配", "code": "media_sync_not_ready"},
		})
		return
	}

	rejectRetry := func(msg, auditSummary string) {
		s.recordRejectedSyncAudit(r, identity, "storage", "storage_sync_retry", "media_sync", "", "重试补传任务", "invalid_request", auditSummary)
		protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
			"detail": map[string]any{"error": msg, "code": "invalid_request"},
		})
	}

	var req struct {
		Rels   json.RawMessage `json:"rels"`
		JobIDs json.RawMessage `json:"job_ids"`
	}
	if err := decodeOptionalStrictAdminJSON(r, 256<<10, &req); err != nil {
		rejectRetry(err.Error(), "重试补传请求体非法")
		return
	}

	// 严格区分字段省略（nil -> 允许空体或 {} 全量重试）与显式空数组/null/混合传参/空白元素（一律 400 拒绝且零变更，A19/A20）。
	jobIDs, hasJobIDs, err := parseRetryStringList(req.JobIDs, "job_ids")
	if err != nil {
		rejectRetry(err.Error(), "重试补传 job_ids 参数非法")
		return
	}
	rels, hasRels, err := parseRetryStringList(req.Rels, "rels")
	if err != nil {
		rejectRetry(err.Error(), "重试补传 rels 参数非法")
		return
	}
	if hasJobIDs && hasRels {
		rejectRetry("job_ids 与 rels 不能同时指定", "重试补传同时指定 job_ids 与 rels")
		return
	}

	scopeKind := ops.ScopeKindGlobal
	scopeMap := map[string]any{"mode": "all_failed"}
	if hasJobIDs {
		scopeKind = ops.ScopeKindIDs
		scopeMap = map[string]any{"mode": "job_ids", "count": len(jobIDs)}
	} else if hasRels {
		scopeKind = ops.ScopeKindIDs
		scopeMap = map[string]any{"mode": "rels", "count": len(rels)}
	}
	auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
		Module:      "storage",
		Action:      "storage_sync_retry",
		TargetType:  "media_sync",
		TargetID:    "sync_queue",
		TargetLabel: "WebDAV 补传队列",
		ScopeKind:   scopeKind,
		Scope:       scopeMap,
		Summary:     "手动重试失败的图片补传任务",
	})
	if !auditOK {
		return
	}

	var retried int64
	switch {
	case hasJobIDs:
		retried, err = syncCtrl.RetryFailedJobs(r.Context(), jobIDs)
	case hasRels:
		retried, err = syncCtrl.RetryFailedByRels(r.Context(), rels)
	default:
		retried, err = syncCtrl.RetryFailedJobs(r.Context(), nil)
	}
	if err != nil {
		auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
			Status:     ops.OpStatusFailed,
			ReasonCode: "media_sync_retry_failed",
			Summary:    "重试失败补传任务执行失败",
		})
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{"error": "重试补传任务失败，请稍后重试", "code": "media_sync_retry_failed"},
		})
		return
	}
	auditSess.Finalize(w, r, ops.FinalizeSyncInput{
		Status:  ops.OpStatusSucceeded,
		Diff:    map[string]any{"retried": retried},
		Summary: fmt.Sprintf("手动重试补传任务完成：重新入队 %d 条", retried),
	})
	resp := map[string]any{
		"ok":      true,
		"retried": retried,
	}
	if opID := strings.TrimSpace(auditSess.OperationID()); opID != "" {
		resp["operation_id"] = opID
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, resp)
}

// handleAPIMediaRetentionRun 处理 POST /api/images/retention/run：
// 管理员显式触发一次三通道独立保留期巡检（本地原图、远端 WebDAV、缩略图缓存）。
func (s *Server) handleAPIMediaRetentionRun(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	runner := s.mediaRetention()
	if runner == nil {
		if s.domainNotReady(storage.DomainGallery) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainGallery)
			return
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{"error": "保留期清理引擎尚未装配", "code": "media_retention_not_ready"},
		})
		return
	}
	auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
		Module:      "storage",
		Action:      "storage_retention_run",
		TargetType:  "storage",
		TargetID:    "retention",
		TargetLabel: "图片保留期清理",
		ScopeKind:   ops.ScopeKindGlobal,
		Summary:     "手动触发三通道图片保留期巡检",
	})
	if !auditOK {
		return
	}
	report, err := runner.RunOnce(r.Context())
	if err != nil {
		auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
			Status:     ops.OpStatusFailed,
			ReasonCode: "media_retention_run_failed",
			Summary:    "手动执行图片保留期巡检失败",
		})
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{"error": "执行保留期巡检失败，请稍后重试", "code": "media_retention_run_failed"},
		})
		return
	}
	totalErrors := report.Local.Errors + report.Remote.Errors + report.Thumbnails.Errors
	finalStatus := ops.OpStatusSucceeded
	if totalErrors > 0 {
		finalStatus = ops.OpStatusPartial
	}
	auditSess.Finalize(w, r, ops.FinalizeSyncInput{
		Status: finalStatus,
		Diff: map[string]any{
			"local_removed":     report.Local.Removed,
			"remote_removed":    report.Remote.Removed,
			"thumbnail_removed": report.Thumbnails.Removed,
			"local_errors":      report.Local.Errors,
			"remote_errors":     report.Remote.Errors,
			"thumbnail_errors":  report.Thumbnails.Errors,
			"errors":            totalErrors,
		},
		Summary: fmt.Sprintf("手动保留期巡检完成（本地删 %d，远端删 %d，缩略图删 %d，错误 %d）", report.Local.Removed, report.Remote.Removed, report.Thumbnails.Removed, totalErrors),
	})
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"ok":     true,
		"report": report,
	})
}

// isSameHTTPOrigin 严格比较两个 HTTP(S) URL 的 (scheme, strings.ToLower(hostname), effectivePort) 是否完全同源。
func isSameHTTPOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	schemeA := strings.ToLower(strings.TrimSpace(a.Scheme))
	schemeB := strings.ToLower(strings.TrimSpace(b.Scheme))
	if schemeA == "" || schemeA != schemeB {
		return false
	}
	hostA := strings.ToLower(strings.TrimSpace(a.Hostname()))
	hostB := strings.ToLower(strings.TrimSpace(b.Hostname()))
	if hostA == "" || hostA != hostB {
		return false
	}
	return effectiveHTTPPort(schemeA, a.Port()) == effectiveHTTPPort(schemeB, b.Port())
}

func effectiveHTTPPort(scheme, port string) string {
	if port != "" {
		return port
	}
	switch scheme {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

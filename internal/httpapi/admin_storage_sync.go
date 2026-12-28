package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// MediaSyncController 是管理端操控 P4 WebDAV 持久化补传队列、手动历史同步与远端复核的窄端口。
type MediaSyncController interface {
	StartHistorySync(ctx context.Context, nodeID string) (media.HistorySyncResult, error)
	GetSyncStatus(ctx context.Context, batchID string) (media.MediaSyncStatusSummary, error)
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

// handleAPIStorageWebDAVTest 处理 POST /api/storage/webdav/test：
// 仅执行只读连通性与根目录存在性探测，绝不改变默认写入节点、绝不触发历史图片上传，响应严格脱敏。
func (s *Server) handleAPIStorageWebDAVTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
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

	rawBytes, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	if err != nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
			"detail": map[string]any{"error": "读取请求体失败", "code": "invalid_request"},
		})
		return
	}
	var req struct {
		NodeID   string  `json:"node_id"`
		URL      string  `json:"url"`
		RootPath *string `json:"root_path"`
		Username *string `json:"username"`
		Password string  `json:"password"`
	}
	if len(strings.TrimSpace(string(rawBytes))) > 0 {
		if err := jsonio.Unmarshal(rawBytes, &req); err != nil {
			protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
				"detail": map[string]any{"error": "请求体必须是合法 JSON 对象", "code": "invalid_request"},
			})
			return
		}
	}

	nodeID := strings.TrimSpace(req.NodeID)
	rawURL := strings.TrimSpace(req.URL)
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
				protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
					"detail": map[string]any{"error": err.Error(), "code": "validation_error"},
				})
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
			protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
				"detail": map[string]any{"error": err.Error(), "code": "validation_error"},
			})
			return
		}
		var parseErr error
		parsedReqURL, parseErr = url.Parse(rawURL)
		if parseErr != nil {
			protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
				"detail": map[string]any{"error": "WebDAV 节点 URL 格式无效", "code": "validation_error"},
			})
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
					protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
						"detail": map[string]any{
							"error": "修改节点地址后请重新输入 WebDAV 密码",
							"code":  "validation_error",
						},
					})
					return
				}
			}
		}
	}
	if rootPath == "" {
		rootPath = config.DefaultWebDAVRootPath
	}

	if targetURL == "" {
		protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
			"detail": map[string]any{"error": "请填写 WebDAV 节点 URL", "code": "validation_error"},
		})
		return
	}
	if err := config.ValidateWebDAVNodeURL(targetURL); err != nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
			"detail": map[string]any{"error": err.Error(), "code": "validation_error"},
		})
		return
	}
	if err := config.ValidateWebDAVRootPath(rootPath); err != nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
			"detail": map[string]any{"error": err.Error(), "code": "validation_error"},
		})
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
	if msg == "" {
		if res.OK {
			msg = "WebDAV 连接测试成功"
		} else {
			msg = "WebDAV 连接测试未通过"
		}
	}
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

// handleAPIMediaSyncHistory 处理 POST /api/images/sync/history（Q1 手动触发历史图片分批同步至 WebDAV）。
func (s *Server) handleAPIMediaSyncHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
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
	if r.Body != nil {
		rawBytes, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		if err != nil {
			protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
				"detail": map[string]any{"error": "读取请求体失败", "code": "invalid_request"},
			})
			return
		}
		if len(strings.TrimSpace(string(rawBytes))) > 0 {
			if err := jsonio.Unmarshal(rawBytes, &req); err != nil {
				protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
					"detail": map[string]any{"error": "请求体必须是合法 JSON 对象", "code": "invalid_request"},
				})
				return
			}
		}
	}

	res, err := syncCtrl.StartHistorySync(r.Context(), strings.TrimSpace(req.NodeID))
	if err != nil {
		status := http.StatusServiceUnavailable
		code := "history_sync_failed"
		msg := "发起历史图片同步失败"
		switch {
		case errors.Is(err, media.ErrRemoteNodeDisabled):
			status = http.StatusBadRequest
			code = "node_disabled"
			msg = "目标 WebDAV 节点当前已禁用，请先启用节点或选择其他已启用节点"
		case errors.Is(err, media.ErrRemoteNodeNotFound), errors.Is(err, media.ErrRemoteNodeNotConfigured):
			status = http.StatusBadRequest
			code = "node_not_configured"
			msg = "请先配置并指定一个已启用的 WebDAV 目标节点"
		}
		protocol.WriteJSONFor(w, r.Method, status, map[string]any{
			"detail": map[string]any{"error": msg, "code": code},
		})
		return
	}

	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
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
	})
}

// handleAPIMediaSyncRetry 处理 POST /api/images/sync/retry（支持按 rels、job_ids 或全量重试失败补传任务）。
func (s *Server) handleAPIMediaSyncRetry(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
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
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{"error": "同步队列引擎尚未装配", "code": "media_sync_not_ready"},
		})
		return
	}

	var req struct {
		Rels   []string `json:"rels"`
		JobIDs []string `json:"job_ids"`
	}
	if r.Body != nil {
		rawBytes, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
		if err != nil {
			protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
				"detail": map[string]any{"error": "读取请求体失败", "code": "invalid_request"},
			})
			return
		}
		if len(strings.TrimSpace(string(rawBytes))) > 0 {
			if err := jsonio.Unmarshal(rawBytes, &req); err != nil {
				protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
					"detail": map[string]any{"error": "请求体必须是合法 JSON 对象", "code": "invalid_request"},
				})
				return
			}
		}
	}

	var (
		retried int64
		err     error
	)
	switch {
	case len(req.JobIDs) > 0:
		retried, err = syncCtrl.RetryFailedJobs(r.Context(), req.JobIDs)
	case len(req.Rels) > 0:
		retried, err = syncCtrl.RetryFailedByRels(r.Context(), req.Rels)
	default:
		retried, err = syncCtrl.RetryFailedJobs(r.Context(), nil)
	}
	if err != nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{"error": "重试补传任务失败，请稍后重试", "code": "media_sync_retry_failed"},
		})
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"ok":      true,
		"retried": retried,
	})
}

// handleAPIMediaRetentionRun 处理 POST /api/images/retention/run：
// 管理员显式触发一次三通道独立保留期巡检（本地原图、远端 WebDAV、缩略图缓存）。
func (s *Server) handleAPIMediaRetentionRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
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
	report, err := runner.RunOnce(r.Context())
	if err != nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{"error": "执行保留期巡检失败，请稍后重试", "code": "media_retention_run_failed"},
		})
		return
	}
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

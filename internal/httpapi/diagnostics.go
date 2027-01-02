package httpapi

import (
	"fmt"
	"io"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// handleAPIDiagnosticsImages 处理管理员单张图片检测（POST /api/diagnostics/images，R3 / AC5）：
//   - 严格校验管理员会话 Cookie + 同源 Origin + X-CSRF-Token（绝不接受 API Key）；
//   - 强制校验 confirm_quota_consumption=true（防止误触消耗真实上游额度）且强制 N=1；
//   - 复用统一 ImageService、上游账号池、代理、限流、风控与图库，用量独立记录为 caller_kind="admin_diagnostic"；
//   - 成功与失败均返回实际耗时 elapsed_ms 及脱敏诊断信息。
func (s *Server) handleAPIDiagnosticsImages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	if s.ImageService == nil {
		if s.domainNotReady(storage.DomainImageTasks) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainImageTasks)
			return
		}
		s.writeDiagnosticError(w, r, http.StatusServiceUnavailable, media.ErrCodeChannelUnavailable, media.ErrTypeServer,
			"图片生成服务尚未装配", 0, 0)
		return
	}
	if r.Body == nil {
		s.recordRejectedSyncAudit(r, identity, "diagnostics", "diagnostic_image_run", "diagnostic_image", "", "管理员单图检测", media.ErrCodeInvalidRequest, "管理员单图检测请求体为空")
		s.writeDiagnosticError(w, r, http.StatusBadRequest, media.ErrCodeInvalidRequest, media.ErrTypeInvalidRequest,
			"请求体不能为空", 0, 0)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxImageEditBodyBytes)
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	lowerType := strings.ToLower(strings.TrimSpace(mediaType))

	var (
		fields svcImageFields
		svcErr *media.ServiceError
	)
	switch {
	case strings.HasPrefix(lowerType, "multipart/form-data"):
		fields, svcErr = parseMultipartImageFields(r)
	case lowerType == "" || lowerType == "application/json" || strings.HasSuffix(lowerType, "+json"):
		fields, svcErr = parseJSONImageEditFields(r)
	default:
		s.recordRejectedSyncAudit(r, identity, "diagnostics", "diagnostic_image_run", "diagnostic_image", "", "管理员单图检测", media.ErrCodeInvalidRequest, "管理员单图检测 Content-Type 不支持")
		s.writeDiagnosticError(w, r, http.StatusBadRequest, media.ErrCodeInvalidRequest, media.ErrTypeInvalidRequest,
			"Content-Type 必须是 application/json 或 multipart/form-data", 0, 0)
		return
	}
	if svcErr != nil {
		code := firstNonEmptyAuditStr(svcErr.Code, media.ErrCodeInvalidRequest)
		s.recordRejectedSyncAudit(r, identity, "diagnostics", "diagnostic_image_run", "diagnostic_image", "", "管理员单图检测", code, "管理员单图检测请求参数解析未通过")
		s.writeDiagnosticError(w, r, svcErr.HTTPStatus, svcErr.Code, svcErr.Type, svcErr.Message, 0, svcErr.RetryAfterSecs)
		return
	}

	if !fields.ConfirmQuota {
		s.recordRejectedSyncAudit(r, identity, "diagnostics", "diagnostic_image_run", "diagnostic_image", "", fields.Model, "quota_confirmation_required", "管理员单图检测被拒绝：未确认额度消耗")
		s.writeDiagnosticError(w, r, http.StatusBadRequest, "quota_confirmation_required", media.ErrTypeInvalidRequest,
			"管理员单图检测可能消耗真实上游额度，请先确认额度消耗提示（confirm_quota_consumption=true）", 0, 0)
		return
	}

	// 若前端显式选择了渠道，校验所选模型确实归属该渠道，防止渠道/模型错配误导排障。
	selectedChannel := strings.ToLower(strings.TrimSpace(fields.ChannelID))
	if selectedChannel != "" && strings.TrimSpace(fields.Model) != "" {
		if spec, found := s.registry().ResolveImageModelWithConfig(s.config(), fields.Model); found && spec.ChannelID != selectedChannel {
			s.recordRejectedSyncAudit(r, identity, "diagnostics", "diagnostic_image_run", "diagnostic_image", "", fields.Model, media.ErrCodeInvalidRequest, "管理员单图检测渠道与模型不匹配")
			s.writeDiagnosticError(w, r, http.StatusBadRequest, media.ErrCodeInvalidRequest, media.ErrTypeInvalidRequest,
				fmt.Sprintf("模型 %q 属于渠道 %q，与所选检测渠道 %q 不匹配", spec.ID, spec.ChannelID, selectedChannel), 0, 0)
			return
		}
	}

	op := media.OpGenerate
	switch strings.ToLower(strings.TrimSpace(fields.Operation)) {
	case "", "generate", "image":
		op = media.OpGenerate
		if fields.HasReferenceField {
			s.recordRejectedSyncAudit(r, identity, "diagnostics", "diagnostic_image_run", "diagnostic_image", "", fields.Model, media.ErrCodeUnsupportedOperation, "文生图检测模式不接受参考图或蒙版")
			s.writeDiagnosticError(w, r, http.StatusBadRequest, media.ErrCodeUnsupportedOperation, media.ErrTypeInvalidRequest,
				"文生图检测模式不接受参考图或蒙版；如需测试参考图编辑，请切换到 edit 模式", 0, 0)
			return
		}
	case "edit":
		op = media.OpEdit
	default:
		s.recordRejectedSyncAudit(r, identity, "diagnostics", "diagnostic_image_run", "diagnostic_image", "", fields.Model, media.ErrCodeUnsupportedOperation, "管理员单图检测 operation 参数不支持")
		s.writeDiagnosticError(w, r, http.StatusBadRequest, media.ErrCodeUnsupportedOperation, media.ErrTypeInvalidRequest,
			"operation 仅支持 generate 或 edit", 0, 0)
		return
	}

	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idemKey == "" {
		idemKey = fields.IdempotencyKey
	}
	if idemKey == "" {
		// 调试中心单次手动提交未指定标识时自动生成独立幂等标识（design.md）。
		idemKey = "diag-" + observability.NewID()
	}

	// 严格禁记 prompt 与图片二进制，仅留痕安全元数据（model/operation/size/quality/response_format）。
	auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
		Module:      "diagnostics",
		Action:      "diagnostic_image_run",
		TargetType:  "diagnostic_image",
		TargetLabel: firstNonEmptyAuditStr(fields.Model, string(op)),
		ScopeKind:   ops.ScopeKindSingle,
		Scope: map[string]any{
			"channel_id":      selectedChannel,
			"model":           fields.Model,
			"operation":       string(op),
			"size":            fields.Size,
			"quality":         fields.Quality,
			"response_format": fields.ResponseFormat,
			"reference_count": len(fields.Images),
			"has_mask":        fields.Mask != nil,
		},
		Summary: fmt.Sprintf("执行管理员单图检测（%s / %s）", fields.Model, string(op)),
	})
	if !auditOK {
		return
	}

	callerID := "admin"
	callerName := "管理员单图检测"
	if identity != nil && strings.TrimSpace(identity.ID) != "" {
		callerID = strings.TrimSpace(identity.ID)
	}

	execReq := media.ExecuteRequest{
		CallerKind:     media.CallerAdminDiagnostic,
		CallerID:       callerID,
		CallerName:     callerName,
		IdempotencyKey: idemKey,
		RequestID:      observability.RequestIDFrom(r.Context()),
		TraceID:        observability.TraceIDFrom(r.Context()),
		Operation:      op,
		Model:          fields.Model,
		Prompt:         fields.Prompt,
		Size:           fields.Size,
		Quality:        fields.Quality,
		ResponseFormat: fields.ResponseFormat,
		BaseURL:        s.mediaBaseURL(r),
		N:              fields.N,
		Images:         fields.Images,
		Mask:           fields.Mask,
	}

	startedAt := time.Now()
	callRec, ctx := s.calls().Start(r.Context(), observability.CallInfo{
		Endpoint:   "/api/diagnostics/images",
		Model:      fields.Model,
		ChannelID:  s.channelForModel(fields.Model),
		Operation:  string(op),
		IdentityID: callerID,
	})
	completed := false
	defer func() {
		if !completed {
			if rec := recover(); rec != nil {
				callRec.Complete(http.StatusInternalServerError, fmt.Errorf("panic during diagnostic image execution"))
				panic(rec)
			}
			callRec.Complete(http.StatusInternalServerError, nil)
		}
	}()

	execReq.OnStage = func(stage, status string) {
		callRec.RecordStage(stage, status)
	}
	execReq.OnMetaResolved = func(resolvedChannel, _, resolvedModel string) {
		callRec.UpdateMeta(resolvedChannel, "", resolvedModel)
	}
	execReq.OnRouteAssigned = func(resolvedChannel, resolvedLine string) {
		callRec.AssignRoute(resolvedChannel, resolvedLine)
	}

	res, err := s.ImageService.Execute(ctx, execReq)
	elapsedMS := time.Since(startedAt).Milliseconds()
	if elapsedMS < 0 {
		elapsedMS = 0
	}
	if err != nil {
		mapped := asMediaServiceError(err)
		completed = true
		callRec.Complete(mapped.HTTPStatus, mapped)
		finStatus := ops.OpStatusFailed
		if mapped.HTTPStatus >= 400 && mapped.HTTPStatus < 500 && mapped.HTTPStatus != http.StatusTooManyRequests {
			finStatus = ops.OpStatusRejected
		}
		auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
			Status:     finStatus,
			ReasonCode: mapped.Code,
			Diff: map[string]any{
				"http_status": mapped.HTTPStatus,
				"elapsed_ms":  elapsedMS,
				"operation":   string(op),
				"model":       fields.Model,
			},
			Summary: fmt.Sprintf("管理员单图检测未成功（code=%s, HTTP %d）", mapped.Code, mapped.HTTPStatus),
		})
		s.writeDiagnosticError(w, r, mapped.HTTPStatus, mapped.Code, mapped.Type, mapped.Message, elapsedMS, mapped.RetryAfterSecs)
		return
	}

	callRec.UpdateMeta(res.ChannelID, "", res.Model)
	completed = true
	callRec.Complete(http.StatusOK, nil)
	reportedElapsed := res.ElapsedMS
	if reportedElapsed <= 0 {
		reportedElapsed = elapsedMS
	}
	auditSess.Finalize(w, r, ops.FinalizeSyncInput{
		Status:      ops.OpStatusSucceeded,
		TargetID:    res.TaskID,
		TargetLabel: firstNonEmptyAuditStr(res.Model, fields.Model),
		Diff: map[string]any{
			"task_id":     res.TaskID,
			"channel_id":  res.ChannelID,
			"line_id":     res.LineID,
			"model":       res.Model,
			"operation":   string(op),
			"elapsed_ms":  reportedElapsed,
			"replayed":    res.Replayed,
			"saved_count": len(res.SavedRels),
		},
		Summary: fmt.Sprintf("管理员单图检测成功（%s / %s，耗时 %dms）", res.ChannelID, res.Model, reportedElapsed),
	})
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"task_id":      res.TaskID,
		"created":      res.Created,
		"channel_id":   res.ChannelID,
		"line_id":      res.LineID,
		"model":        res.Model,
		"operation":    string(op),
		"elapsed_ms":   reportedElapsed,
		"replayed":     res.Replayed,
		"saved_rels":   res.SavedRels,
		"proxy_source": res.ProxySource,
		"caller_kind":  string(media.CallerAdminDiagnostic),
		"data":         res.Data,
	})
}

// handleAPIDiagnosticsPendingVerifications 列出处于 pending_verification 待人工核验的内部图片任务
// （含覆盖恢复后仅留存在 jm_dedup_facts 中的孤立防重事实），支持可选精确 task_id、channel 与分页，
// 并为每条记录签发绑定当前维护世代与记录版本/摘要的不透明 resolution_token。
func (s *Server) handleAPIDiagnosticsPendingVerifications(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.domainNotReady(storage.DomainImageTasks) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainImageTasks)
		return
	}

	pq, errCode, errMsg := parsePendingVerificationsQuery(r.URL)
	if errCode != "" {
		s.writeDiagnosticError(w, r, http.StatusBadRequest, errCode, media.ErrTypeInvalidRequest, errMsg, 0, 0)
		return
	}

	signer := s.resolutionTokenSigner()
	epoch := s.currentMaintenanceEpoch()

	if reader := s.imageTaskReader(); !isNilInterface(reader) {
		res, err := reader.ListPendingVerifications(r.Context(), pq, signer, epoch)
		if err != nil {
			s.writeDiagnosticError(w, r, http.StatusServiceUnavailable, "pending_verifications_read_failed", media.ErrTypeServer,
				"待核验任务查询失败，请检查数据库连接后重试", 0, 0)
			return
		}
		if res.Items == nil {
			res.Items = []media.PendingVerificationItem{}
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, res)
		return
	}

	svc := s.imageService()
	now := time.Now().UTC()
	if svc == nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, media.PendingVerificationListResult{
			Items:    []media.PendingVerificationItem{},
			Total:    0,
			Page:     pq.Page,
			PageSize: pq.PageSize,
			AsOf:     now.Format(time.RFC3339),
		})
		return
	}

	// 非 SQL 内存模式 fallback：构造与 SQLImageTaskReader 完全一致的脱敏 DTO 并签发 resolution_token。
	rawItems := svc.ListPendingVerifications()
	seen := make(map[string]struct{}, len(rawItems))
	filtered := make([]media.PendingVerificationItem, 0, len(rawItems))
	for _, rec := range rawItems {
		if pq.TaskID != "" && rec.TaskID != pq.TaskID {
			continue
		}
		if pq.ChannelID != "" && !strings.EqualFold(strings.TrimSpace(rec.ChannelID), pq.ChannelID) {
			continue
		}
		if _, dup := seen[rec.TaskID]; dup {
			continue
		}
		seen[rec.TaskID] = struct{}{}
		item, err := media.BuildPendingVerificationItemFromRecord(rec, signer, epoch, now)
		if err != nil {
			s.writeDiagnosticError(w, r, http.StatusInternalServerError, media.ErrCodeUpstreamError, media.ErrTypeServer,
				"待核验任务令牌签发失败，请稍后重试", 0, 0)
			return
		}
		filtered = append(filtered, item)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		if filtered[i].UpdatedAt != filtered[j].UpdatedAt {
			return filtered[i].UpdatedAt > filtered[j].UpdatedAt
		}
		if filtered[i].CreatedAt != filtered[j].CreatedAt {
			return filtered[i].CreatedAt > filtered[j].CreatedAt
		}
		return filtered[i].TaskID < filtered[j].TaskID
	})

	total := int64(len(filtered))
	offset := (pq.Page - 1) * pq.PageSize
	paged := []media.PendingVerificationItem{}
	if offset < len(filtered) {
		end := offset + pq.PageSize
		if end > len(filtered) {
			end = len(filtered)
		}
		paged = filtered[offset:end]
	}

	protocol.WriteJSONFor(w, r.Method, http.StatusOK, media.PendingVerificationListResult{
		Items:    paged,
		Total:    total,
		Page:     pq.Page,
		PageSize: pq.PageSize,
		AsOf:     now.Format(time.RFC3339),
	})
}

// handleAPIDiagnosticsResolvePending 处理管理员对 pending_verification 任务的人工核验裁决：
//   - 强制要求显式合法 action（confirm_failed | allow_retry | confirm_succeeded），空/未知一律 400；
//   - 强制要求并验签 resolution_token（核对签名、task_id 匹配与维护世代），缺失/失效/错任务一律 409；
//   - 携带经过验签的 ResolutionCondition 进入 ImageService 执行任务锁与存储层 CAS；
//   - 成功响应返回脱敏后的任务摘要 DTO（剥离幂等键、指纹、上游 ID、代理来源与提示词）。
func (s *Server) handleAPIDiagnosticsResolvePending(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	if s.domainNotReady(storage.DomainImageTasks) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainImageTasks)
		return
	}
	svc := s.imageService()
	if svc == nil {
		s.writeDiagnosticError(w, r, http.StatusServiceUnavailable, media.ErrCodeChannelUnavailable, media.ErrTypeServer,
			"图片生成服务尚未装配", 0, 0)
		return
	}
	taskID, idErr := validateImageTaskIDParam(r.PathValue("id"), true)
	if idErr != nil {
		s.recordRejectedSyncAudit(r, identity, "diagnostics", "pending_verification_resolve", "image_task", "", "待核验人工裁决", media.ErrCodeInvalidRequest, "待核验裁决 task_id 参数无效")
		s.writeDiagnosticError(w, r, http.StatusBadRequest, media.ErrCodeInvalidRequest, media.ErrTypeInvalidRequest,
			"无效的 task_id 参数", 0, 0)
		return
	}

	var body struct {
		Action          string   `json:"action"`
		ResolutionToken string   `json:"resolution_token"`
		Reason          string   `json:"reason"`
		UpstreamID      string   `json:"upstream_id"`
		Images          []string `json:"images"`
	}
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxImageEditBodyBytes))
		if err != nil {
			s.recordRejectedSyncAudit(r, identity, "diagnostics", "pending_verification_resolve", "image_task", taskID, taskID, media.ErrCodeInvalidRequest, "待核验裁决请求读取失败")
			s.writeDiagnosticError(w, r, http.StatusBadRequest, media.ErrCodeInvalidRequest, media.ErrTypeInvalidRequest,
				"读取请求体失败", 0, 0)
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := jsonio.Unmarshal(raw, &body); err != nil {
				s.recordRejectedSyncAudit(r, identity, "diagnostics", "pending_verification_resolve", "image_task", taskID, taskID, media.ErrCodeInvalidRequest, "待核验裁决请求 JSON 非法")
				s.writeDiagnosticError(w, r, http.StatusBadRequest, media.ErrCodeInvalidRequest, media.ErrTypeInvalidRequest,
					"请求体必须是合法 JSON 对象", 0, 0)
				return
			}
		}
	}

	action := media.PendingResolutionAction(strings.ToLower(strings.TrimSpace(body.Action)))
	switch action {
	case media.ResolutionConfirmFailed, media.ResolutionAllowRetry, media.ResolutionConfirmSucceeded:
	default:
		s.recordRejectedSyncAudit(r, identity, "diagnostics", "pending_verification_resolve", "image_task", taskID, taskID, media.ErrCodeInvalidRequest, "待核验裁决 action 非法")
		s.writeDiagnosticError(w, r, http.StatusBadRequest, media.ErrCodeInvalidRequest, media.ErrTypeInvalidRequest,
			"action 必须显式指定为 confirm_failed、allow_retry 或 confirm_succeeded", 0, 0)
		return
	}

	rawToken := strings.TrimSpace(body.ResolutionToken)
	if rawToken == "" {
		s.recordRejectedSyncAudit(r, identity, "diagnostics", "pending_verification_resolve", "image_task", taskID, taskID, media.ErrCodeStaleResolutionToken, "待核验裁决缺少有效条件令牌")
		s.writeDiagnosticError(w, r, http.StatusConflict, media.ErrCodeStaleResolutionToken, media.ErrTypeInvalidRequest,
			"缺少有效核验条件令牌（resolution_token），请刷新待核验列表后重试", 0, 0)
		return
	}
	cond, verifyErr := s.resolutionTokenSigner().Verify(rawToken)
	if verifyErr != nil {
		s.recordRejectedSyncAudit(r, identity, "diagnostics", "pending_verification_resolve", "image_task", taskID, taskID, media.ErrCodeStaleResolutionToken, "待核验裁决条件令牌无效或已失效")
		s.writeDiagnosticError(w, r, http.StatusConflict, media.ErrCodeStaleResolutionToken, media.ErrTypeInvalidRequest,
			"核验条件令牌无效或已失效，请刷新待核验列表后重试", 0, 0)
		return
	}
	if cond.TaskID != taskID {
		s.recordRejectedSyncAudit(r, identity, "diagnostics", "pending_verification_resolve", "image_task", taskID, taskID, media.ErrCodeStaleResolutionToken, "待核验裁决条件令牌与任务不匹配")
		s.writeDiagnosticError(w, r, http.StatusConflict, media.ErrCodeStaleResolutionToken, media.ErrTypeInvalidRequest,
			"核验条件令牌与目标任务不匹配，请刷新待核验列表后重试", 0, 0)
		return
	}
	if cond.MaintenanceEpoch != s.currentMaintenanceEpoch() {
		s.recordRejectedSyncAudit(r, identity, "diagnostics", "pending_verification_resolve", "image_task", taskID, taskID, media.ErrCodeStaleResolutionToken, "待核验裁决条件令牌因维护世代变更失效")
		s.writeDiagnosticError(w, r, http.StatusConflict, media.ErrCodeStaleResolutionToken, media.ErrTypeInvalidRequest,
			"系统已发生维护、恢复或重启，核验条件令牌已失效，请刷新待核验列表后重试", 0, 0)
		return
	}

	var recovered []media.ProviderImageOutput
	for idx, rawImg := range body.Images {
		decoded, decErr := decodeInlineImageString(rawImg, fmt.Sprintf("images[%d]", idx))
		if decErr != nil {
			s.recordRejectedSyncAudit(r, identity, "diagnostics", "pending_verification_resolve", "image_task", taskID, taskID, decErr.Code, "待核验裁决补充图片解码失败")
			s.writeDiagnosticError(w, r, decErr.HTTPStatus, decErr.Code, decErr.Type, decErr.Message, 0, 0)
			return
		}
		recovered = append(recovered, media.ProviderImageOutput{
			Bytes:       decoded.Bytes,
			ContentType: decoded.ContentType,
		})
	}

	// 严格禁记 resolution_token 与图片二进制，仅留痕任务 ID、裁决动作与补充图张数。
	auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
		Module:      "diagnostics",
		Action:      "pending_verification_resolve",
		TargetType:  "image_task",
		TargetID:    taskID,
		TargetLabel: taskID,
		ScopeKind:   ops.ScopeKindSingle,
		Scope: map[string]any{
			"resolution_action":     string(action),
			"recovered_image_count": len(recovered),
		},
		Summary: fmt.Sprintf("对待核验任务 %s 执行人工裁决 %s", taskID, string(action)),
	})
	if !auditOK {
		return
	}

	rec, err := svc.ResolvePendingVerification(r.Context(), media.ResolvePendingInput{
		TaskID:           taskID,
		Action:           action,
		Reason:           strings.TrimSpace(body.Reason),
		UpstreamID:       strings.TrimSpace(body.UpstreamID),
		RecoveredOutputs: recovered,
		Condition:        &cond,
	})
	if err != nil {
		mapped := asMediaServiceError(err)
		finStatus := ops.OpStatusFailed
		if mapped.HTTPStatus >= 400 && mapped.HTTPStatus < 500 {
			finStatus = ops.OpStatusRejected
		}
		auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
			Status:     finStatus,
			ReasonCode: mapped.Code,
			Summary:    fmt.Sprintf("待核验任务 %s 人工裁决未完成（%s）", taskID, mapped.Code),
		})
		s.writeDiagnosticError(w, r, mapped.HTTPStatus, mapped.Code, mapped.Type, mapped.Message, 0, mapped.RetryAfterSecs)
		return
	}
	auditSess.Finalize(w, r, ops.FinalizeSyncInput{
		Status: ops.OpStatusSucceeded,
		Diff: map[string]any{
			"resolution_action":     string(action),
			"resulting_status":      string(rec.Status),
			"recovered_image_count": len(recovered),
		},
		Summary: fmt.Sprintf("待核验任务 %s 人工裁决完成：%s -> %s", taskID, string(action), string(rec.Status)),
	})
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"item": media.SanitizeResolvedPendingTask(rec),
	})
}

func (s *Server) writeDiagnosticError(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	code string,
	errType string,
	message string,
	elapsedMS int64,
	retryAfterSecs int,
) {
	if retryAfterSecs > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSecs))
	}
	if status < 400 {
		status = http.StatusInternalServerError
	}
	detail := map[string]any{
		"error":      message,
		"code":       code,
		"type":       errType,
		"elapsed_ms": elapsedMS,
	}
	if retryAfterSecs > 0 {
		detail["retry_after_secs"] = retryAfterSecs
	}
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{"detail": detail})
}

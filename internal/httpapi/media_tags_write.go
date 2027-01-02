package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const galleryWriteBodyLimit = 4 << 20

var errGalleryBodyTooLarge = errors.New("请求体超过 4 MiB 限制")

// handleMediaImageTagsSet 处理 POST /api/images/tags。它保持 Python `{ok,tags}`
// 成功形状，并附加 generation/idempotency/degraded 元数据；唯一落盘者是 GalleryDomain。
func (s *Server) handleMediaImageTagsSet(w http.ResponseWriter, r *http.Request) {
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	path, tags, meta, err := parseGallerySetTags(r)
	if err != nil {
		status := http.StatusBadRequest
		code := "invalid_request"
		if errors.Is(err, errGalleryBodyTooLarge) {
			status = http.StatusRequestEntityTooLarge
			code = "request_too_large"
		}
		s.recordRejectedSyncAudit(r, identity, "gallery", "image_tags_set", "image", "", "", code, "设置图片标签请求格式错误")
		s.writeGalleryError(w, r, status, code, err.Error(), nil)
		return
	}
	if !s.galleryTagsWriteReady(w, r) {
		return
	}
	actor := media.GalleryActor{
		RequestID: observability.RequestIDFrom(r.Context()),
		TraceID:   observability.TraceIDFrom(r.Context()),
	}
	if identity != nil {
		actor.ID = identity.ID
	}
	_, isSQL := s.GalleryTags.(*media.SQLGalleryTagDomain)
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:         "gallery",
		Action:         "image_tags_set",
		TargetType:     "image",
		TargetID:       path,
		TargetLabel:    path,
		ScopeKind:      ops.ScopeKindSingle,
		IdempotencyKey: meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("gallery", "image_tags_set", map[string]any{
			"path": strings.TrimSpace(path),
			"tags": media.NormalizeTags(tags),
		}),
		Summary: "设置图片标签 " + path,
	})
	if !auditOK {
		return
	}
	result, err := s.GalleryTags.SetTags(auditCtx, path, tags, meta, actor)
	if err != nil {
		st, code := classifyGalleryWriteErr(err)
		txAudit.RecordFailure(r, err, st, code, "设置图片标签未完成")
		s.writeGalleryWriteError(w, r, err)
		return
	}
	txAudit.FinalizeFallback(w, r, result.Idempotent, ops.FinalizeSyncInput{
		Status:                ops.OpStatusSucceeded,
		TargetID:              path,
		TargetLabel:           path,
		Diff:                  map[string]any{"tags": append([]string{}, result.Tags...)},
		Summary:               fmt.Sprintf("设置图片 %s 标签（%d 项）", path, len(result.Tags)),
		ReleaseIdempotencyKey: result.Generation == result.PreviousGeneration,
	})
	payload := galleryResultPayload(result)
	payload["ok"] = true
	payload["tags"] = append([]string{}, result.Tags...)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// handleMediaImageTagByName 处理 DELETE /api/images/tags/{tag}。domain 负责 trim、空值
// 校验和全记录删除语义；handler 不直接写 image_tags.json，也不再次获取 owner permit。
func (s *Server) handleMediaImageTagByName(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	tagName := r.PathValue("tag")
	meta, err := parseGalleryDeleteMeta(r)
	if err != nil {
		status := http.StatusBadRequest
		code := "invalid_request"
		if errors.Is(err, errGalleryBodyTooLarge) {
			status = http.StatusRequestEntityTooLarge
			code = "request_too_large"
		}
		s.recordRejectedSyncAudit(r, identity, "gallery", "image_tag_delete", "image_tag", tagName, tagName, code, "删除图片标签请求格式错误")
		s.writeGalleryError(w, r, status, code, err.Error(), nil)
		return
	}
	if !s.galleryTagsWriteReady(w, r) {
		return
	}
	actor := media.GalleryActor{
		RequestID: observability.RequestIDFrom(r.Context()),
		TraceID:   observability.TraceIDFrom(r.Context()),
	}
	if identity != nil {
		actor.ID = identity.ID
	}
	_, isSQL := s.GalleryTags.(*media.SQLGalleryTagDomain)
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:             "gallery",
		Action:             "image_tag_delete",
		TargetType:         "image_tag",
		TargetID:           tagName,
		TargetLabel:        tagName,
		ScopeKind:          ops.ScopeKindGlobal,
		IdempotencyKey:     meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("gallery", "image_tag_delete", map[string]any{"tag": strings.TrimSpace(tagName)}),
		Summary:            "全局删除图片标签 " + tagName,
	})
	if !auditOK {
		return
	}
	result, err := s.GalleryTags.DeleteTag(auditCtx, tagName, meta, actor)
	if err != nil {
		st, code := classifyGalleryWriteErr(err)
		txAudit.RecordFailure(r, err, st, code, "全局删除图片标签未完成")
		s.writeGalleryWriteError(w, r, err)
		return
	}
	txAudit.FinalizeFallback(w, r, result.Idempotent, ops.FinalizeSyncInput{
		Status:                ops.OpStatusSucceeded,
		TargetID:              tagName,
		TargetLabel:           tagName,
		Diff:                  map[string]any{"tag": tagName, "removed_from": result.RemovedFrom},
		Summary:               fmt.Sprintf("全局删除图片标签 %s（影响 %d 张图片）", tagName, result.RemovedFrom),
		ReleaseIdempotencyKey: result.RemovedFrom == 0,
	})
	payload := galleryResultPayload(result)
	payload["ok"] = true
	payload["removed_from"] = result.RemovedFrom
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

func classifyGalleryWriteErr(err error) (status, code string) {
	if errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		return ops.OpStatusRejected, "idempotency_conflict"
	}
	var generation *media.GalleryGenerationConflictError
	if errors.As(err, &generation) {
		return ops.OpStatusRejected, "generation_conflict"
	}
	var idem *media.GalleryIdempotencyConflictError
	if errors.As(err, &idem) {
		return ops.OpStatusRejected, "idempotency_conflict"
	}
	var stale *media.StaleGalleryTagsError
	if errors.As(err, &stale) {
		return ops.OpStatusRejected, "stale_gallery_tags"
	}
	var notFound *media.GalleryNotFoundError
	if errors.As(err, &notFound) {
		return ops.OpStatusRejected, "not_found"
	}
	var validation *media.GalleryValidationError
	if errors.As(err, &validation) {
		return ops.OpStatusRejected, "validation_error"
	}
	var unavailable *media.GalleryUnavailableError
	if errors.As(err, &unavailable) {
		return ops.OpStatusFailed, "gallery_unavailable"
	}
	var disabled *media.GalleryWriteNotEnabledError
	if errors.As(err, &disabled) {
		return ops.OpStatusFailed, "write_not_enabled"
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ops.OpStatusFailed, "cancelled"
	}
	return ops.OpStatusFailed, "gallery_write_failed"
}

// galleryTagsWriteReady 判断装配与后端能力。
func (s *Server) galleryTagsWriteReady(w http.ResponseWriter, r *http.Request) bool {
	if s != nil && s.GalleryTags != nil {
		return true
	}
	if s != nil && s.domainNotReady(storage.DomainGallery) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainGallery)
		return false
	}
	if s != nil && !storage.JSONCompatible(s.storage().Backend().Type) {
		s.writeGalleryError(w, r, http.StatusServiceUnavailable, "storage_backend_unsupported",
			"Gallery 标签写入仅支持 JSON 存储后端", nil)
		return false
	}
	s.writeGalleryError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
		"Gallery 标签写入未启用：存储路径或本地 catalog 未装配", nil)
	return false
}

func (s *Server) writeGalleryWriteError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		s.writeGalleryError(w, r, http.StatusConflict, "idempotency_conflict", "相同的幂等键已用于不同参数的请求", nil)
		return
	}
	if errors.Is(err, storage.ErrAuditUnavailable) {
		s.writeAuditUnavailable(w, r)
		return
	}
	var generation *media.GalleryGenerationConflictError
	if errors.As(err, &generation) {
		s.writeGalleryError(w, r, http.StatusConflict, "generation_conflict", "Gallery 标签版本已变化，请刷新后重试", &generation.Current)
		return
	}
	var idem *media.GalleryIdempotencyConflictError
	if errors.As(err, &idem) {
		s.writeGalleryError(w, r, http.StatusConflict, "idempotency_conflict", "该幂等键已用于不同的 Gallery 标签请求", nil)
		return
	}
	var stale *media.StaleGalleryTagsError
	if errors.As(err, &stale) {
		// 只回显安全冲突语义：不暴露文件路径、checksum、sidecar 状态或标签内容。
		s.writeGalleryError(w, r, http.StatusConflict, "stale_gallery_tags", "Gallery 标签数据已被外部修改，请刷新后重试", nil)
		return
	}
	var notFound *media.GalleryNotFoundError
	if errors.As(err, &notFound) {
		s.writeGalleryError(w, r, http.StatusNotFound, "not_found", "image not found", nil)
		return
	}
	var validation *media.GalleryValidationError
	if errors.As(err, &validation) {
		s.writeGalleryError(w, r, http.StatusBadRequest, "validation_error", validation.Message, nil)
		return
	}
	var unavailable *media.GalleryUnavailableError
	if errors.As(err, &unavailable) {
		s.writeGalleryError(w, r, http.StatusServiceUnavailable, "gallery_unavailable", "Gallery 标签存储不可用，请检查恢复状态", nil)
		return
	}
	var disabled *media.GalleryWriteNotEnabledError
	if errors.As(err, &disabled) {
		s.writeGalleryError(w, r, http.StatusServiceUnavailable, "write_not_enabled", "Gallery 标签写入未启用", nil)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.writeGalleryError(w, r, http.StatusServiceUnavailable, "cancelled", "Gallery 标签写入已取消", nil)
		return
	}
	if s.Logger != nil {
		// 诊断只进入服务端日志；先统一脱敏，避免内部路径、JSON 内容或请求凭据外泄。
		s.Logger.Error(map[string]any{
			"event": "gallery_tags_write_failed",
			"error": observability.RedactAuth(err.Error(), 1000),
		})
	}
	s.writeGalleryError(w, r, http.StatusInternalServerError, "gallery_write_failed", "Gallery 标签写入失败，请稍后重试", nil)
}

// writeGalleryError 输出非 /v1 FastAPI `{"detail": {...}}` envelope。
func (s *Server) writeGalleryError(w http.ResponseWriter, r *http.Request, status int, code, message string, generation *uint64) {
	detail := map[string]any{"error": message, "code": code}
	if generation != nil {
		detail["generation"] = *generation
		detail["current_generation"] = *generation
	}
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{"detail": detail})
}

func galleryResultPayload(result media.GalleryTagResult) map[string]any {
	payload := map[string]any{
		"generation":          result.Generation,
		"current_generation":  result.CurrentGeneration,
		"previous_generation": result.PreviousGeneration,
		"idempotent":          result.Idempotent,
		"degraded":            result.Degraded,
	}
	if result.SnapshotID != "" {
		payload["snapshot_id"] = result.SnapshotID
	}
	return payload
}

func parseGallerySetTags(r *http.Request) (string, []string, media.GalleryWriteMeta, error) {
	raw, err := readGalleryWriteBody(r, false)
	if err != nil {
		return "", nil, media.GalleryWriteMeta{}, err
	}
	pathValue, ok := raw["path"]
	if !ok {
		return "", nil, media.GalleryWriteMeta{}, errors.New("path 字段不能为空")
	}
	path, ok := pathValue.(string)
	if !ok {
		return "", nil, media.GalleryWriteMeta{}, errors.New("path 字段必须是字符串")
	}
	tagsValue, ok := raw["tags"]
	if !ok || tagsValue == nil {
		return "", nil, media.GalleryWriteMeta{}, errors.New("tags 字段必须是字符串数组")
	}
	items, ok := tagsValue.([]any)
	if !ok {
		return "", nil, media.GalleryWriteMeta{}, errors.New("tags 字段必须是字符串数组")
	}
	tags := make([]string, 0, len(items))
	for _, item := range items {
		tag, ok := item.(string)
		if !ok {
			return "", nil, media.GalleryWriteMeta{}, errors.New("tags 字段必须是字符串数组")
		}
		tags = append(tags, tag)
	}
	meta, err := galleryWriteMetaFrom(raw)
	return path, tags, meta, err
}

func parseGalleryDeleteMeta(r *http.Request) (media.GalleryWriteMeta, error) {
	raw, err := readGalleryWriteBody(r, true)
	if err != nil {
		return media.GalleryWriteMeta{}, err
	}
	return galleryWriteMetaFrom(raw)
}

func readGalleryWriteBody(r *http.Request, allowEmpty bool) (map[string]any, error) {
	if r == nil || r.Body == nil {
		if allowEmpty {
			return map[string]any{}, nil
		}
		return nil, errors.New("请求体不能为空")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, galleryWriteBodyLimit+1))
	if err != nil {
		return nil, fmt.Errorf("读取请求体失败：%v", err)
	}
	if len(body) > galleryWriteBodyLimit {
		return nil, errGalleryBodyTooLarge
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		if allowEmpty {
			return map[string]any{}, nil
		}
		return nil, errors.New("请求体不能为空")
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(body, &raw); err != nil || raw == nil {
		if err == nil {
			err = errors.New("不是 JSON 对象")
		}
		return nil, fmt.Errorf("请求体必须是 JSON 对象：%v", err)
	}
	return raw, nil
}

func galleryWriteMetaFrom(raw map[string]any) (media.GalleryWriteMeta, error) {
	meta := media.GalleryWriteMeta{}
	if value, ok := raw["expected_generation"]; ok {
		generation, err := parseUint64(value)
		if err != nil {
			return meta, fmt.Errorf("expected_generation 必须是非负整数：%v", err)
		}
		meta.ExpectedGeneration = &generation
	}
	if value, ok := raw["idempotency_key"]; ok && value != nil {
		key, ok := value.(string)
		if !ok {
			return meta, errors.New("idempotency_key 字段必须是字符串")
		}
		meta.IdempotencyKey = strings.TrimSpace(key)
	}
	return meta, nil
}

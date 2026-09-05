package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/state"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const galleryWriteBodyLimit = 4 << 20

var errGalleryBodyTooLarge = errors.New("请求体超过 4 MiB 限制")

// handleMediaImageTagsSet 处理 POST /api/images/tags。它保持 Python `{ok,tags}`
// 成功形状，并附加 generation/idempotency/degraded 元数据；唯一落盘者是 GalleryDomain。
func (s *Server) handleMediaImageTagsSet(w http.ResponseWriter, r *http.Request) {
	identity, authErr := auth.RequireAdmin(s.Config, r, s.storage())
	if authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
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
	result, err := s.GalleryTags.SetTags(r.Context(), path, tags, meta, actor)
	if err != nil {
		s.writeGalleryWriteError(w, r, err)
		return
	}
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
	identity, authErr := auth.RequireAdmin(s.Config, r, s.storage())
	if authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
		return
	}
	meta, err := parseGalleryDeleteMeta(r)
	if err != nil {
		status := http.StatusBadRequest
		code := "invalid_request"
		if errors.Is(err, errGalleryBodyTooLarge) {
			status = http.StatusRequestEntityTooLarge
			code = "request_too_large"
		}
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
	result, err := s.GalleryTags.DeleteTag(r.Context(), r.PathValue("tag"), meta, actor)
	if err != nil {
		s.writeGalleryWriteError(w, r, err)
		return
	}
	payload := galleryResultPayload(result)
	payload["ok"] = true
	payload["removed_from"] = result.RemovedFrom
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// galleryTagsWriteReady 只判断装配/后端能力；active+go 与 feature flag 判断由
// GalleryDomain 内部唯一 WithWrite 调用完成，防止 HTTP 与 domain 双重获取 owner permit。
func (s *Server) galleryTagsWriteReady(w http.ResponseWriter, r *http.Request) bool {
	if s == nil || s.Control == nil || s.Control.Owner(control.DomainGallery) == nil {
		s.writeGalleryError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"Gallery 标签写入未启用：owner 未激活或 Go 写 flag 关闭", nil)
		return false
	}
	if s.GalleryTags != nil {
		return true
	}
	if !storage.JSONCompatible(s.storage().Backend().Type) {
		s.writeGalleryError(w, r, http.StatusServiceUnavailable, "storage_backend_unsupported",
			"Gallery 标签写入仅支持 JSON 存储后端", nil)
		return false
	}
	s.writeGalleryError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
		"Gallery 标签写入未启用：存储路径或本地 catalog 未装配", nil)
	return false
}

func (s *Server) writeGalleryWriteError(w http.ResponseWriter, r *http.Request, err error) {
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
	var denied *state.WriteDeniedError
	if errors.As(err, &denied) {
		s.writeGalleryError(w, r, http.StatusServiceUnavailable, "write_not_enabled", "Gallery 标签写入未启用：owner 未激活或 Go 写 flag 关闭", nil)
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

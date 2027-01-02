package httpapi

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	// maxImageGenerationBodyBytes 限制纯 JSON 文生图请求体上限（256 KiB），拦截伪造超大文本或暗带图片载荷。
	maxImageGenerationBodyBytes = 256 << 10
	// maxImageEditBodyBytes 限制图片编辑请求体总大小上限（36 MiB，足以容纳 25 MiB 原始图片经 base64 或 multipart 封装）。
	maxImageEditBodyBytes = 36 << 20
	// multipartParseMemoryBytes 控制 multipart 解析时驻留内存上限，超出部分写入临时文件并在请求结束立即清理。
	multipartParseMemoryBytes = 8 << 20
)

// handleV1ImagesGenerations 处理 POST /v1/images/generations：
// 严格要求独立应用 API Key 鉴权，同步返回 OpenAI Images 格式结果或 OpenAI error 对象。
func (s *Server) handleV1ImagesGenerations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	capture := v1CallCaptureFromContext(r.Context())
	if s.ImageService == nil && s.domainNotReady(storage.DomainImageTasks) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainImageTasks)
		return
	}
	identity, authErr := auth.RequireAPIKey(r, s.keySource())
	if authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
		return
	}
	capture.SetCallerAPIKey(identity.ID, identity.Name)
	if !s.enforceBusinessIPAccess(w, r, identity, true) {
		return
	}

	execReq, svcErr := s.parseV1ImageGenerationRequest(r, identity)
	if svcErr != nil {
		capture.SetError(svcErr.Code, svcErr.Type, svcErr.Message, observability.StageIngress)
		writeOpenAIServiceError(w, r, svcErr)
		return
	}
	capture.SetRequestParams(execReq)
	s.executeV1ImageRequest(w, r, execReq)
}

// handleV1ImagesEdits 处理 POST /v1/images/edits：
// 支持 multipart/form-data（image / image[] / images + 可选 mask）与 application/json（base64 / data URL），
// 严格要求独立应用 API Key 鉴权，同步返回 OpenAI Images 格式结果或 OpenAI error 对象。
func (s *Server) handleV1ImagesEdits(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	capture := v1CallCaptureFromContext(r.Context())
	if s.ImageService == nil && s.domainNotReady(storage.DomainImageTasks) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainImageTasks)
		return
	}
	identity, authErr := auth.RequireAPIKey(r, s.keySource())
	if authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
		return
	}
	capture.SetCallerAPIKey(identity.ID, identity.Name)
	if !s.enforceBusinessIPAccess(w, r, identity, true) {
		return
	}

	execReq, svcErr := s.parseV1ImageEditRequest(w, r, identity)
	if svcErr != nil {
		capture.SetError(svcErr.Code, svcErr.Type, svcErr.Message, observability.StageIngress)
		writeOpenAIServiceError(w, r, svcErr)
		return
	}
	capture.SetRequestParams(execReq)
	s.executeV1ImageRequest(w, r, execReq)
}

func (s *Server) executeV1ImageRequest(w http.ResponseWriter, r *http.Request, execReq media.ExecuteRequest) {
	capture := v1CallCaptureFromContext(r.Context())
	if s == nil || s.ImageService == nil {
		svcErr := &media.ServiceError{
			HTTPStatus: http.StatusServiceUnavailable,
			Code:       media.ErrCodeChannelUnavailable,
			Type:       media.ErrTypeServer,
			Message:    "image generation service is not configured",
		}
		capture.SetError(svcErr.Code, svcErr.Type, svcErr.Message, observability.StageIngress)
		writeOpenAIServiceError(w, r, svcErr)
		return
	}

	endpoint := "/v1/images/generations"
	opName := "image"
	if execReq.Operation == media.OpEdit {
		endpoint = "/v1/images/edits"
		opName = "edit"
	}
	channelID := s.channelForModel(execReq.Model)
	started, ctx := s.calls().Start(r.Context(), observability.CallInfo{
		CallID:     observability.CallIDFrom(r.Context()),
		Endpoint:   endpoint,
		Model:      execReq.Model,
		ChannelID:  channelID,
		Operation:  opName,
		IdentityID: execReq.CallerID,
	})
	completed := false
	defer func() {
		if !completed {
			if rec := recover(); rec != nil {
				traceSnap := started.CompleteAndSnapshot(http.StatusInternalServerError, errors.New("panic during image execution"), "")
				capture.SetTrace(traceSnap)
				panic(rec)
			}
			traceSnap := started.CompleteAndSnapshot(http.StatusInternalServerError, nil, "")
			capture.SetTrace(traceSnap)
		}
	}()

	execReq.OnStage = func(stage, status string) {
		started.RecordStage(stage, status)
	}
	execReq.OnSubStage = func(subStage, status, reason string) {
		started.RecordSubStage(subStage, status, reason)
	}
	execReq.OnMetaResolved = func(resolvedChannel, _, resolvedModel string) {
		started.UpdateMeta(resolvedChannel, "", resolvedModel)
	}
	execReq.OnRouteAssigned = func(resolvedChannel, resolvedLine string) {
		started.AssignRoute(resolvedChannel, resolvedLine)
	}
	execReq.OnExecutionObserved = func(obs media.ExecutionObservation) {
		capture.ApplyExecutionObservation(obs)
	}

	res, err := s.ImageService.Execute(ctx, execReq)
	if err != nil {
		svcErr := asMediaServiceError(err)
		completed = true
		traceSnap := started.CompleteAndSnapshot(svcErr.HTTPStatus, svcErr, "")
		capture.SetError(svcErr.Code, svcErr.Type, svcErr.Message, "")
		capture.SetTrace(traceSnap)
		writeOpenAIServiceError(w, r, svcErr)
		return
	}

	started.UpdateMeta(res.ChannelID, "", res.Model)
	completed = true
	traceSnap := started.CompleteAndSnapshot(http.StatusOK, nil, "")
	capture.SetSucceeded(res)
	capture.SetTrace(traceSnap)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"created": res.Created,
		"data":    res.Data,
	})
}

func (s *Server) parseV1ImageGenerationRequest(r *http.Request, identity *auth.Identity) (media.ExecuteRequest, *media.ServiceError) {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeUnsupportedOperation,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "POST /v1/images/generations accepts JSON text-to-image requests only; use POST /v1/images/edits for reference images",
		}
	}

	if r.Body == nil {
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "request body is required",
		}
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxImageGenerationBodyBytes+1))
	if err != nil {
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "failed to read request body",
		}
	}
	if len(raw) > maxImageGenerationBodyBytes {
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "request body exceeds maximum allowed size for text-to-image generation",
		}
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "request body must be a non-empty JSON object",
		}
	}

	var obj map[string]any
	if err := jsonio.Unmarshal(raw, &obj); err != nil || obj == nil {
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "request body must be valid JSON",
		}
	}

	// 严禁在文生图入口暗带参考图字段或将其静默丢弃降级（R12 / R13 / design.md）。
	for _, refKey := range []string{"image", "images", "image[]", "mask", "reference_images", "input_images"} {
		if v, exists := obj[refKey]; exists && v != nil {
			return media.ExecuteRequest{}, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeUnsupportedOperation,
				Type:       media.ErrTypeInvalidRequest,
				Message:    "image generation endpoint does not accept reference images or mask; use POST /v1/images/edits",
			}
		}
	}

	model, ok := stringField(obj, "model")
	if !ok {
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "model must be a string",
		}
	}
	prompt, ok := stringField(obj, "prompt")
	if !ok {
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "prompt must be a string",
		}
	}
	size, ok := stringField(obj, "size")
	if !ok {
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "size must be a string",
		}
	}
	quality, ok := stringField(obj, "quality")
	if !ok {
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "quality must be a string",
		}
	}
	respFmt, ok := stringField(obj, "response_format")
	if !ok {
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "response_format must be a string",
		}
	}
	n, ok := optionalPositiveIntField(obj, "n", 1)
	if !ok {
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "n must be a positive integer",
		}
	}

	return media.ExecuteRequest{
		CallerKind:      media.CallerAPIKey,
		CallerID:        identity.ID,
		CallerName:      identity.Name,
		AllowedChannels: identity.AllowedChannels,
		AllowedRoutes:   identity.AllowedRoutes,
		IdempotencyKey:  strings.TrimSpace(r.Header.Get("Idempotency-Key")),
		RequestID:       observability.RequestIDFrom(r.Context()),
		TraceID:         observability.TraceIDFrom(r.Context()),
		Operation:       media.OpGenerate,
		Model:           model,
		Prompt:          prompt,
		Size:            size,
		Quality:         quality,
		ResponseFormat:  respFmt,
		BaseURL:         s.mediaBaseURL(r),
		N:               n,
	}, nil
}

func (s *Server) parseV1ImageEditRequest(w http.ResponseWriter, r *http.Request, identity *auth.Identity) (media.ExecuteRequest, *media.ServiceError) {
	if r.Body == nil {
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "request body is required",
		}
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
		return media.ExecuteRequest{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "Content-Type must be multipart/form-data or application/json",
		}
	}
	if svcErr != nil {
		return media.ExecuteRequest{}, svcErr
	}

	return media.ExecuteRequest{
		CallerKind:      media.CallerAPIKey,
		CallerID:        identity.ID,
		CallerName:      identity.Name,
		AllowedChannels: identity.AllowedChannels,
		AllowedRoutes:   identity.AllowedRoutes,
		IdempotencyKey:  strings.TrimSpace(r.Header.Get("Idempotency-Key")),
		RequestID:       observability.RequestIDFrom(r.Context()),
		TraceID:         observability.TraceIDFrom(r.Context()),
		Operation:       media.OpEdit,
		Model:           fields.Model,
		Prompt:          fields.Prompt,
		Size:            fields.Size,
		Quality:         fields.Quality,
		ResponseFormat:  fields.ResponseFormat,
		BaseURL:         s.mediaBaseURL(r),
		N:               fields.N,
		Images:          fields.Images,
		Mask:            fields.Mask,
	}, nil
}

type svcImageFields struct {
	ChannelID         string
	Operation         string
	Model             string
	Prompt            string
	Size              string
	Quality           string
	ResponseFormat    string
	IdempotencyKey    string
	N                 int
	ConfirmQuota      bool
	HasConfirmQuota   bool
	HasReferenceField bool
	Images            []media.ImageInput
	Mask              *media.ImageInput
}

func parseMultipartImageFields(r *http.Request) (svcImageFields, *media.ServiceError) {
	if err := r.ParseMultipartForm(multipartParseMemoryBytes); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return svcImageFields{}, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeInvalidImage,
				Type:       media.ErrTypeInvalidRequest,
				Message:    "total request payload exceeds maximum allowed size",
			}
		}
		return svcImageFields{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "invalid multipart/form-data request",
		}
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}

	out := svcImageFields{
		ChannelID:      firstNonBlankForm(r, "channel_id", "channel"),
		Operation:      firstNonBlankForm(r, "operation"),
		Model:          strings.TrimSpace(r.FormValue("model")),
		Prompt:         strings.TrimSpace(r.FormValue("prompt")),
		Size:           strings.TrimSpace(r.FormValue("size")),
		Quality:        strings.TrimSpace(r.FormValue("quality")),
		ResponseFormat: strings.TrimSpace(r.FormValue("response_format")),
		IdempotencyKey: strings.TrimSpace(r.FormValue("idempotency_key")),
		N:              1,
	}
	if rawN := strings.TrimSpace(r.FormValue("n")); rawN != "" {
		parsedN, err := strconv.Atoi(rawN)
		if err != nil || parsedN < 1 {
			return svcImageFields{}, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeInvalidRequest,
				Type:       media.ErrTypeInvalidRequest,
				Message:    "n must be a positive integer",
			}
		}
		out.N = parsedN
	}
	if rawConfirm := strings.TrimSpace(r.FormValue("confirm_quota_consumption")); rawConfirm != "" {
		out.HasConfirmQuota = true
		switch strings.ToLower(rawConfirm) {
		case "1", "true", "yes", "on":
			out.ConfirmQuota = true
		}
	}

	if r.MultipartForm != nil {
		allowedImageKeys := map[string]bool{
			"image":            true,
			"image[]":          true,
			"images":           true,
			"reference_images": true,
			"input_images":     true,
		}
		for fileKey, headers := range r.MultipartForm.File {
			if len(headers) == 0 {
				continue
			}
			if fileKey != "mask" && !allowedImageKeys[fileKey] {
				return svcImageFields{}, &media.ServiceError{
					HTTPStatus: http.StatusBadRequest,
					Code:       media.ErrCodeUnsupportedOperation,
					Type:       media.ErrTypeInvalidRequest,
					Message:    fmt.Sprintf("unsupported multipart file upload field %q", fileKey),
				}
			}
		}
		for _, fieldKey := range []string{"image", "image[]", "images", "reference_images", "input_images"} {
			for _, fh := range r.MultipartForm.File[fieldKey] {
				out.HasReferenceField = true
				input, readErr := readMultipartImageFile(fh)
				if readErr != nil {
					return svcImageFields{}, readErr
				}
				out.Images = append(out.Images, input)
			}
		}
		// 若调用方把参考图字段作为文本字段放在 multipart value 中，同样严格解码校验，绝不静默丢弃。
		for _, fieldKey := range []string{"image", "image[]", "images", "reference_images", "input_images"} {
			for _, rawVal := range r.MultipartForm.Value[fieldKey] {
				out.HasReferenceField = true
				if strings.TrimSpace(rawVal) == "" {
					return svcImageFields{}, &media.ServiceError{
						HTTPStatus: http.StatusBadRequest,
						Code:       media.ErrCodeInvalidImage,
						Type:       media.ErrTypeInvalidRequest,
						Message:    fmt.Sprintf("%s is empty", fieldKey),
					}
				}
				input, decErr := decodeInlineImageString(rawVal, fieldKey)
				if decErr != nil {
					return svcImageFields{}, decErr
				}
				out.Images = append(out.Images, input)
			}
		}

		maskFiles := r.MultipartForm.File["mask"]
		if len(maskFiles) > 1 {
			return svcImageFields{}, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeInvalidRequest,
				Type:       media.ErrTypeInvalidRequest,
				Message:    "at most one mask file is allowed",
			}
		}
		if len(maskFiles) == 1 {
			out.HasReferenceField = true
			maskInput, readErr := readMultipartImageFile(maskFiles[0])
			if readErr != nil {
				return svcImageFields{}, readErr
			}
			out.Mask = &maskInput
		} else if maskVals, hasMaskVal := r.MultipartForm.Value["mask"]; hasMaskVal && len(maskVals) > 0 {
			out.HasReferenceField = true
			rawMask := strings.TrimSpace(maskVals[0])
			if rawMask == "" {
				return svcImageFields{}, &media.ServiceError{
					HTTPStatus: http.StatusBadRequest,
					Code:       media.ErrCodeInvalidImage,
					Type:       media.ErrTypeInvalidRequest,
					Message:    "mask image is empty",
				}
			}
			maskInput, decErr := decodeInlineImageString(rawMask, "mask")
			if decErr != nil {
				return svcImageFields{}, decErr
			}
			out.Mask = &maskInput
		}
	}

	return out, nil
}

func readMultipartImageFile(fh *multipart.FileHeader) (media.ImageInput, *media.ServiceError) {
	if fh == nil {
		return media.ImageInput{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidImage,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "empty image upload part",
		}
	}
	f, err := fh.Open()
	if err != nil {
		return media.ImageInput{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidImage,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "failed to open uploaded image part",
		}
	}
	defer f.Close()

	// 多读 1 字节以便精确交给 ImageService 拦截单张 > 10 MiB，同时保护进程不发生无界内存分配。
	raw, err := io.ReadAll(io.LimitReader(f, media.DefaultMaxSingleImageBytes+1))
	if err != nil {
		return media.ImageInput{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidImage,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "failed to read uploaded image bytes",
		}
	}
	return media.ImageInput{
		Bytes:       raw,
		ContentType: strings.TrimSpace(fh.Header.Get("Content-Type")),
		FileName:    fh.Filename,
	}, nil
}

func parseJSONImageEditFields(r *http.Request) (svcImageFields, *media.ServiceError) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return svcImageFields{}, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeInvalidImage,
				Type:       media.ErrTypeInvalidRequest,
				Message:    "total request payload exceeds maximum allowed size",
			}
		}
		return svcImageFields{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "failed to read request body",
		}
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return svcImageFields{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "request body must be a non-empty JSON object",
		}
	}
	var obj map[string]any
	if err := jsonio.Unmarshal(raw, &obj); err != nil || obj == nil {
		return svcImageFields{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "request body must be valid JSON",
		}
	}

	model, ok := stringField(obj, "model")
	if !ok {
		return svcImageFields{}, invalidFieldTypeError("model", "string")
	}
	prompt, ok := stringField(obj, "prompt")
	if !ok {
		return svcImageFields{}, invalidFieldTypeError("prompt", "string")
	}
	size, ok := stringField(obj, "size")
	if !ok {
		return svcImageFields{}, invalidFieldTypeError("size", "string")
	}
	quality, ok := stringField(obj, "quality")
	if !ok {
		return svcImageFields{}, invalidFieldTypeError("quality", "string")
	}
	respFmt, ok := stringField(obj, "response_format")
	if !ok {
		return svcImageFields{}, invalidFieldTypeError("response_format", "string")
	}
	channelID, ok := stringField(obj, "channel_id")
	if !ok {
		return svcImageFields{}, invalidFieldTypeError("channel_id", "string")
	}
	if channelID == "" {
		channelID, ok = stringField(obj, "channel")
		if !ok {
			return svcImageFields{}, invalidFieldTypeError("channel", "string")
		}
	}
	operation, ok := stringField(obj, "operation")
	if !ok {
		return svcImageFields{}, invalidFieldTypeError("operation", "string")
	}
	idemKey, ok := stringField(obj, "idempotency_key")
	if !ok {
		return svcImageFields{}, invalidFieldTypeError("idempotency_key", "string")
	}
	n, ok := optionalPositiveIntField(obj, "n", 1)
	if !ok {
		return svcImageFields{}, invalidFieldTypeError("n", "positive integer")
	}

	out := svcImageFields{
		ChannelID:      channelID,
		Operation:      operation,
		Model:          model,
		Prompt:         prompt,
		Size:           size,
		Quality:        quality,
		ResponseFormat: respFmt,
		IdempotencyKey: idemKey,
		N:              n,
	}
	if confirmRaw, exists := obj["confirm_quota_consumption"]; exists && confirmRaw != nil {
		b, isBool := confirmRaw.(bool)
		if !isBool {
			return svcImageFields{}, invalidFieldTypeError("confirm_quota_consumption", "boolean")
		}
		out.HasConfirmQuota = true
		out.ConfirmQuota = b
	}

	for _, key := range []string{"image", "images", "image[]", "reference_images", "input_images"} {
		val, exists := obj[key]
		if !exists || val == nil {
			continue
		}
		out.HasReferenceField = true
		imgs, decErr := parseJSONImageValue(val, key)
		if decErr != nil {
			return svcImageFields{}, decErr
		}
		out.Images = append(out.Images, imgs...)
	}

	if maskVal, exists := obj["mask"]; exists && maskVal != nil {
		out.HasReferenceField = true
		maskStr, isStr := maskVal.(string)
		if !isStr {
			return svcImageFields{}, invalidFieldTypeError("mask", "base64 string or data URL")
		}
		if strings.TrimSpace(maskStr) == "" {
			return svcImageFields{}, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeInvalidImage,
				Type:       media.ErrTypeInvalidRequest,
				Message:    "mask image is empty",
			}
		}
		decoded, decErr := decodeInlineImageString(maskStr, "mask")
		if decErr != nil {
			return svcImageFields{}, decErr
		}
		out.Mask = &decoded
	}
	return out, nil
}

func parseJSONImageValue(val any, fieldName string) ([]media.ImageInput, *media.ServiceError) {
	switch typed := val.(type) {
	case string:
		if strings.TrimSpace(typed) == "" {
			return []media.ImageInput{{Bytes: nil}}, nil
		}
		img, err := decodeInlineImageString(typed, fieldName)
		if err != nil {
			return nil, err
		}
		return []media.ImageInput{img}, nil
	case []any:
		out := make([]media.ImageInput, 0, len(typed))
		for idx, rawItem := range typed {
			str, ok := rawItem.(string)
			if !ok {
				return nil, &media.ServiceError{
					HTTPStatus: http.StatusBadRequest,
					Code:       media.ErrCodeInvalidImage,
					Type:       media.ErrTypeInvalidRequest,
					Message:    fmt.Sprintf("%s[%d] must be a base64 string or data:image/* URL", fieldName, idx),
				}
			}
			img, err := decodeInlineImageString(str, fmt.Sprintf("%s[%d]", fieldName, idx))
			if err != nil {
				return nil, err
			}
			out = append(out, img)
		}
		return out, nil
	default:
		return nil, invalidFieldTypeError(fieldName, "string or array of strings")
	}
}

func decodeInlineImageString(raw string, label string) (media.ImageInput, *media.ServiceError) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return media.ImageInput{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidImage,
			Type:       media.ErrTypeInvalidRequest,
			Message:    fmt.Sprintf("%s is empty", label),
		}
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return media.ImageInput{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidImage,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "remote image URLs are not supported; upload image file or base64 data",
		}
	}

	contentType := ""
	b64Part := trimmed
	if strings.HasPrefix(lower, "data:") {
		header, payload, ok := strings.Cut(trimmed[5:], ",")
		if !ok {
			return media.ImageInput{}, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeInvalidImage,
				Type:       media.ErrTypeInvalidRequest,
				Message:    fmt.Sprintf("%s contains malformed data URL", label),
			}
		}
		lowerHeader := strings.ToLower(header)
		if !strings.Contains(lowerHeader, ";base64") {
			return media.ImageInput{}, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeInvalidImage,
				Type:       media.ErrTypeInvalidRequest,
				Message:    fmt.Sprintf("%s data URL must be base64-encoded", label),
			}
		}
		mediaPart, _, _ := strings.Cut(header, ";")
		contentType = strings.TrimSpace(mediaPart)
		b64Part = strings.TrimSpace(payload)
	}

	decoded, err := decodeFlexibleBase64(b64Part)
	if err != nil || len(decoded) == 0 {
		return media.ImageInput{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidImage,
			Type:       media.ErrTypeInvalidRequest,
			Message:    fmt.Sprintf("%s is not valid base64 image data", label),
		}
	}
	return media.ImageInput{
		Bytes:       decoded,
		ContentType: contentType,
	}, nil
}

func decodeFlexibleBase64(s string) ([]byte, error) {
	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\n', '\r', '\t':
			return -1
		default:
			return r
		}
	}, s)
	if cleaned == "" {
		return nil, errors.New("empty base64")
	}
	if b, err := base64.StdEncoding.DecodeString(cleaned); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(cleaned, "=")); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(cleaned); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(cleaned, "="))
}

func stringField(obj map[string]any, key string) (string, bool) {
	val, exists := obj[key]
	if !exists || val == nil {
		return "", true
	}
	str, ok := val.(string)
	if !ok {
		return "", false
	}
	return strings.TrimSpace(str), true
}

func optionalPositiveIntField(obj map[string]any, key string, def int) (int, bool) {
	val, exists := obj[key]
	if !exists || val == nil {
		return def, true
	}
	parsed, err := parseSignedInt(val)
	if err != nil || parsed < 1 {
		return 0, false
	}
	return parsed, true
}

func parseSignedInt(val any) (int, error) {
	switch typed := val.(type) {
	case int:
		return typed, nil
	case int64:
		return int(typed), nil
	case float64:
		if typed != float64(int(typed)) {
			return 0, errors.New("non-integer")
		}
		return int(typed), nil
	default:
		text := strings.TrimSpace(fmt.Sprint(val))
		n, err := strconv.Atoi(text)
		if err != nil {
			return 0, err
		}
		return n, nil
	}
}

func firstNonBlankForm(r *http.Request, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(r.FormValue(k)); v != "" {
			return v
		}
	}
	return ""
}

func invalidFieldTypeError(field, expected string) *media.ServiceError {
	return &media.ServiceError{
		HTTPStatus: http.StatusBadRequest,
		Code:       media.ErrCodeInvalidRequest,
		Type:       media.ErrTypeInvalidRequest,
		Message:    fmt.Sprintf("%s must be a %s", field, expected),
	}
}

func asMediaServiceError(err error) *media.ServiceError {
	var svcErr *media.ServiceError
	if errors.As(err, &svcErr) && svcErr != nil {
		return svcErr
	}
	return &media.ServiceError{
		HTTPStatus: http.StatusInternalServerError,
		Code:       media.ErrCodeUpstreamError,
		Type:       media.ErrTypeServer,
		Message:    "internal image processing error",
	}
}

func writeOpenAIServiceError(w http.ResponseWriter, r *http.Request, svcErr *media.ServiceError) {
	if svcErr == nil {
		svcErr = &media.ServiceError{
			HTTPStatus: http.StatusInternalServerError,
			Code:       media.ErrCodeUpstreamError,
			Type:       media.ErrTypeServer,
			Message:    "request failed",
		}
	}
	if svcErr.RetryAfterSecs > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(svcErr.RetryAfterSecs))
	}
	status := svcErr.HTTPStatus
	if status < 400 {
		status = http.StatusInternalServerError
	}
	protocol.WriteJSONFor(w, r.Method, status, svcErr.OpenAIPayload())
}

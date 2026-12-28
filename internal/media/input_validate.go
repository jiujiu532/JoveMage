package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/jiujiu532/jovemage/internal/accounts"
)

const (
	// DefaultMaxSingleImageBytes 默认单张输入参考图/Mask 最大字节数（10 MiB）。
	DefaultMaxSingleImageBytes int64 = 10 << 20
	// DefaultMaxTotalImageBytes 默认单次请求全部输入图片+Mask 总字节数上限（25 MiB）。
	DefaultMaxTotalImageBytes int64 = 25 << 20
	// DefaultMaxOutputSingleImageBytes 默认单张上游输出图片最大字节数（32 MiB）。
	DefaultMaxOutputSingleImageBytes int64 = 32 << 20
	// DefaultMaxInputImages 默认单次编辑请求最多参考图张数。
	DefaultMaxInputImages = 16
	// DefaultMaxImageDimension 默认图片单边最大像素（防图像解压炸弹）。
	DefaultMaxImageDimension = 8192
	// DefaultMaxImagePixels 默认单张图片最大总像素（36,000,000 像素，防图像解压炸弹）。
	DefaultMaxImagePixels int64 = 36_000_000
	// DefaultMaxPromptBytes 默认提示词最大 UTF-8 字节长度（32 KiB）。
	DefaultMaxPromptBytes = 32 << 10
	// DefaultMaxGenerateCount 默认单次请求允许的最大生成张数 N。
	DefaultMaxGenerateCount = 4
)

// ImageLimits 控制输入与输出图像的体积、像素尺寸与请求参数边界。
type ImageLimits struct {
	MaxSingleImageBytes       int64
	MaxTotalImageBytes        int64
	MaxOutputSingleImageBytes int64
	MaxInputImages            int
	MaxImageDimension         int
	MaxImagePixels            int64
	MaxPromptBytes            int
	MaxGenerateCount          int
}

func normalizeImageLimits(in ImageLimits) ImageLimits {
	out := in
	if out.MaxSingleImageBytes <= 0 {
		out.MaxSingleImageBytes = DefaultMaxSingleImageBytes
	}
	if out.MaxTotalImageBytes <= 0 {
		out.MaxTotalImageBytes = DefaultMaxTotalImageBytes
	}
	if out.MaxOutputSingleImageBytes <= 0 {
		out.MaxOutputSingleImageBytes = DefaultMaxOutputSingleImageBytes
	}
	if out.MaxInputImages <= 0 {
		out.MaxInputImages = DefaultMaxInputImages
	}
	if out.MaxImageDimension <= 0 {
		out.MaxImageDimension = DefaultMaxImageDimension
	}
	if out.MaxImagePixels <= 0 {
		out.MaxImagePixels = DefaultMaxImagePixels
	}
	if out.MaxPromptBytes <= 0 {
		out.MaxPromptBytes = DefaultMaxPromptBytes
	}
	if out.MaxGenerateCount <= 0 {
		out.MaxGenerateCount = DefaultMaxGenerateCount
	}
	return out
}

// ValidatedImage 描述通过真实格式解码与尺寸边界校验的合法图像。
type ValidatedImage struct {
	Bytes    []byte
	MIMEType string
	Ext      string
	Width    int
	Height   int
	SHA256   string
}

type normalizedExecuteRequest struct {
	CallerKind      CallerKind
	CallerID        string
	CallerName      string
	AllowedChannels []string
	AllowedRoutes   []string
	IdempotencyKey  string
	RequestID       string
	TraceID         string
	Operation       Operation
	Model           ResolvedModel
	Prompt          string
	Size            string
	Quality         string
	ResponseFormat  string // "b64_json" | "url"
	BaseURL         string
	N               int
	Images          []ValidatedImage
	ImageNames      []string
	Mask            *ValidatedImage
	MaskName        string
}

// validateAndNormalizeRequest 执行严格前置校验（0 选号、0 出站、0 生成计量）：
//  1. 校验调用方身份与操作枚举；
//  2. 解析目标模型（绝不回落默认渠道），核查保留渠道归属；
//  3. 核查当前调用方渠道授权（遵循权限先验原则，重放幂等记录前亦必须通过此检查）；
//  4. 核查渠道启用与适配器接线状态；
//  5. 核查文生图/参考图编辑能力与输入图片真实性（PNG/JPEG/GIF/WEBP + 防图像解压炸弹）；
//  6. 核查 Prompt、N（管理员诊断强制 N==1）、ResponseFormat。
func validateAndNormalizeRequest(
	req ExecuteRequest,
	resolve ModelResolver,
	limits ImageLimits,
) (normalizedExecuteRequest, *ServiceError) {
	limits = normalizeImageLimits(limits)

	callerKind := CallerKind(strings.ToLower(strings.TrimSpace(string(req.CallerKind))))
	callerID := strings.TrimSpace(req.CallerID)
	switch callerKind {
	case CallerAPIKey:
		if callerID == "" {
			return normalizedExecuteRequest{}, newServiceError(
				http.StatusForbidden,
				ErrCodePermissionDenied,
				ErrTypePermission,
				"missing API key caller identity",
			)
		}
	case CallerAdminDiagnostic:
		if callerID == "" {
			callerID = "admin"
		}
	default:
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeInvalidRequest,
			ErrTypeInvalidRequest,
			"invalid caller kind",
		)
	}

	op := Operation(strings.ToLower(strings.TrimSpace(string(req.Operation))))
	if op != OpGenerate && op != OpEdit {
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeUnsupportedOperation,
			ErrTypeInvalidRequest,
			"unsupported image operation",
		)
	}

	modelID := strings.TrimSpace(req.Model)
	if modelID == "" || resolve == nil {
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeUnknownModel,
			ErrTypeInvalidRequest,
			"model is required and must match a supported image model",
		)
	}
	resolved, ok := resolve(modelID)
	resolved.ID = firstNonEmpty(strings.TrimSpace(resolved.ID), modelID)
	resolved.ChannelID = strings.ToLower(strings.TrimSpace(resolved.ChannelID))
	resolved.LineID = strings.ToLower(strings.TrimSpace(resolved.LineID))
	if !ok || resolved.ChannelID == "" || !accounts.IsRetainedChannelID(resolved.ChannelID) {
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeUnknownModel,
			ErrTypeInvalidRequest,
			fmt.Sprintf("unknown or unsupported image model %q", sanitizeModelLabel(modelID)),
		)
	}

	// 调用方渠道权限校验（CallerAPIKey 且 AllowedChannels != nil 时必须包含目标渠道；[]string{} 表示 0 渠道可用）。
	if callerKind == CallerAPIKey && req.AllowedChannels != nil {
		permitted := false
		for _, ch := range req.AllowedChannels {
			if strings.ToLower(strings.TrimSpace(ch)) == resolved.ChannelID {
				permitted = true
				break
			}
		}
		if !permitted {
			return normalizedExecuteRequest{}, newServiceError(
				http.StatusForbidden,
				ErrCodePermissionDenied,
				ErrTypePermission,
				fmt.Sprintf("API key is not authorized for channel %q", resolved.ChannelID),
			)
		}
	}

	if !resolved.ChannelEnabled {
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeChannelDisabled,
			ErrTypeInvalidRequest,
			fmt.Sprintf("channel %q is currently disabled", resolved.ChannelID),
		)
	}
	if !resolved.ProviderWired {
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusServiceUnavailable,
			ErrCodeChannelUnavailable,
			ErrTypeServer,
			fmt.Sprintf("channel %q image provider is unavailable", resolved.ChannelID),
		)
	}

	// 操作能力与参考图严禁降级/跨渠道改投检查（R12 / R13 / AC12 / AC13）。
	hasRefImages := len(req.Images) > 0 || req.Mask != nil
	if !resolved.SupportsEdit && (op == OpEdit || hasRefImages) {
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeUnsupportedOperation,
			ErrTypeInvalidRequest,
			fmt.Sprintf("model %q on channel %q does not support image editing or reference images", resolved.ID, resolved.ChannelID),
		)
	}
	if op == OpGenerate {
		if !resolved.SupportsImage {
			return normalizedExecuteRequest{}, newServiceError(
				http.StatusBadRequest,
				ErrCodeUnsupportedOperation,
				ErrTypeInvalidRequest,
				fmt.Sprintf("model %q does not support image generation", resolved.ID),
			)
		}
		if hasRefImages {
			return normalizedExecuteRequest{}, newServiceError(
				http.StatusBadRequest,
				ErrCodeUnsupportedOperation,
				ErrTypeInvalidRequest,
				"image generation endpoint does not accept reference images or mask",
			)
		}
	}
	if op == OpEdit && len(req.Images) == 0 {
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeMissingImage,
			ErrTypeInvalidRequest,
			"at least one reference image is required for image editing",
		)
	}

	// Prompt 校验
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeInvalidRequest,
			ErrTypeInvalidRequest,
			"prompt is required",
		)
	}
	if !utf8.ValidString(prompt) || len(prompt) > limits.MaxPromptBytes {
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeInvalidRequest,
			ErrTypeInvalidRequest,
			"prompt is invalid or exceeds maximum allowed length",
		)
	}

	// 张数 N 校验
	n := req.N
	if n == 0 {
		n = 1
	}
	if n < 1 || n > limits.MaxGenerateCount {
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeInvalidRequest,
			ErrTypeInvalidRequest,
			fmt.Sprintf("n must be between 1 and %d", limits.MaxGenerateCount),
		)
	}
	if callerKind == CallerAdminDiagnostic && n != 1 {
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeInvalidRequest,
			ErrTypeInvalidRequest,
			"admin single-image diagnostic only allows n=1",
		)
	}

	// ResponseFormat 校验
	respFmt := strings.ToLower(strings.TrimSpace(req.ResponseFormat))
	switch respFmt {
	case "", "b64_json":
		respFmt = "b64_json"
	case "url":
		respFmt = "url"
	default:
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeInvalidRequest,
			ErrTypeInvalidRequest,
			"response_format must be \"b64_json\" or \"url\"",
		)
	}

	size := strings.TrimSpace(req.Size)
	quality := strings.TrimSpace(req.Quality)
	if len(size) > 64 || len(quality) > 64 {
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeInvalidRequest,
			ErrTypeInvalidRequest,
			"size or quality parameter is too long",
		)
	}

	// 输入图片与蒙版真实性、大小及像素上限校验
	if len(req.Images) > limits.MaxInputImages {
		return normalizedExecuteRequest{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeInvalidImage,
			ErrTypeInvalidRequest,
			fmt.Sprintf("too many reference images (maximum %d)", limits.MaxInputImages),
		)
	}

	var totalBytes int64
	validatedImages := make([]ValidatedImage, 0, len(req.Images))
	imageNames := make([]string, 0, len(req.Images))
	for idx, img := range req.Images {
		if len(img.Bytes) == 0 {
			return normalizedExecuteRequest{}, newServiceError(
				http.StatusBadRequest,
				ErrCodeInvalidImage,
				ErrTypeInvalidRequest,
				fmt.Sprintf("reference image[%d] is empty", idx),
			)
		}
		totalBytes += int64(len(img.Bytes))
		if totalBytes > limits.MaxTotalImageBytes {
			return normalizedExecuteRequest{}, newServiceError(
				http.StatusBadRequest,
				ErrCodeInvalidImage,
				ErrTypeInvalidRequest,
				"total input image payload exceeds maximum allowed size",
			)
		}
		valid, err := ValidateImageBytes(img.Bytes, limits.MaxSingleImageBytes, limits.MaxImageDimension, limits.MaxImagePixels)
		if err != nil {
			return normalizedExecuteRequest{}, newServiceError(
				http.StatusBadRequest,
				ErrCodeInvalidImage,
				ErrTypeInvalidRequest,
				fmt.Sprintf("reference image[%d] is invalid: %s", idx, err.Error()),
			)
		}
		validatedImages = append(validatedImages, valid)
		imageNames = append(imageNames, sanitizeFileName(img.FileName, fmt.Sprintf("image-%d%s", idx, valid.Ext)))
	}

	var validatedMask *ValidatedImage
	var maskName string
	if req.Mask != nil {
		if len(req.Mask.Bytes) == 0 {
			return normalizedExecuteRequest{}, newServiceError(
				http.StatusBadRequest,
				ErrCodeInvalidImage,
				ErrTypeInvalidRequest,
				"mask image is empty",
			)
		}
		totalBytes += int64(len(req.Mask.Bytes))
		if totalBytes > limits.MaxTotalImageBytes {
			return normalizedExecuteRequest{}, newServiceError(
				http.StatusBadRequest,
				ErrCodeInvalidImage,
				ErrTypeInvalidRequest,
				"total input image payload exceeds maximum allowed size",
			)
		}
		valid, err := ValidateImageBytes(req.Mask.Bytes, limits.MaxSingleImageBytes, limits.MaxImageDimension, limits.MaxImagePixels)
		if err != nil {
			return normalizedExecuteRequest{}, newServiceError(
				http.StatusBadRequest,
				ErrCodeInvalidImage,
				ErrTypeInvalidRequest,
				fmt.Sprintf("mask image is invalid: %s", err.Error()),
			)
		}
		validatedMask = &valid
		maskName = sanitizeFileName(req.Mask.FileName, "mask"+valid.Ext)
	}

	var allowedCopy []string
	if req.AllowedChannels != nil {
		allowedCopy = append([]string{}, req.AllowedChannels...)
	}
	var allowedRoutesCopy []string
	if len(req.AllowedRoutes) > 0 {
		allowedRoutesCopy = append([]string{}, req.AllowedRoutes...)
	}

	return normalizedExecuteRequest{
		CallerKind:      callerKind,
		CallerID:        callerID,
		CallerName:      strings.TrimSpace(req.CallerName),
		AllowedChannels: allowedCopy,
		AllowedRoutes:   allowedRoutesCopy,
		IdempotencyKey:  strings.TrimSpace(req.IdempotencyKey),
		RequestID:       strings.TrimSpace(req.RequestID),
		TraceID:         strings.TrimSpace(req.TraceID),
		Operation:       op,
		Model:           resolved,
		Prompt:          prompt,
		Size:            size,
		Quality:         quality,
		ResponseFormat:  respFmt,
		BaseURL:         strings.TrimSpace(req.BaseURL),
		N:               n,
		Images:          validatedImages,
		ImageNames:      imageNames,
		Mask:            validatedMask,
		MaskName:        maskName,
	}, nil
}

// ValidateImageBytes 使用纯标准库校验字节切片为真实合法的 PNG、JPEG、GIF 或 RIFF+WEBP 图像。
// 先解析头部宽高拦截超限尺寸（防解压炸弹 OOM），再校验完整图像压缩流或容器块完整性。
func ValidateImageBytes(raw []byte, maxBytes int64, maxDimension int, maxPixels int64) (ValidatedImage, error) {
	if len(raw) == 0 {
		return ValidatedImage{}, fmt.Errorf("empty image bytes")
	}
	if maxBytes > 0 && int64(len(raw)) > maxBytes {
		return ValidatedImage{}, fmt.Errorf("image size %d exceeds limit %d", len(raw), maxBytes)
	}
	if maxDimension <= 0 {
		maxDimension = DefaultMaxImageDimension
	}
	if maxPixels <= 0 {
		maxPixels = DefaultMaxImagePixels
	}

	var (
		width    int
		height   int
		mimeType string
		ext      string
	)

	if isRIFFWebPHeader(raw) {
		w, h, err := parseAndVerifyWebP(raw)
		if err != nil {
			return ValidatedImage{}, err
		}
		width, height = w, h
		mimeType = "image/webp"
		ext = ".webp"
	} else {
		cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			return ValidatedImage{}, fmt.Errorf("unsupported or corrupt image header")
		}
		switch strings.ToLower(format) {
		case "png":
			mimeType = "image/png"
			ext = ".png"
		case "jpeg":
			mimeType = "image/jpeg"
			ext = ".jpg"
		case "gif":
			mimeType = "image/gif"
			ext = ".gif"
		default:
			return ValidatedImage{}, fmt.Errorf("unsupported image format %q", format)
		}
		width, height = cfg.Width, cfg.Height
		if err := checkImageDimensions(width, height, maxDimension, maxPixels); err != nil {
			return ValidatedImage{}, err
		}
		// 宽高已证明在安全像素上界内，执行完整图像解码以拦截有合法头部但内容截断/损坏的伪造载荷。
		if _, _, err := image.Decode(bytes.NewReader(raw)); err != nil {
			return ValidatedImage{}, fmt.Errorf("corrupt image stream")
		}
	}

	if err := checkImageDimensions(width, height, maxDimension, maxPixels); err != nil {
		return ValidatedImage{}, err
	}

	sum := sha256.Sum256(raw)
	copied := make([]byte, len(raw))
	copy(copied, raw)

	return ValidatedImage{
		Bytes:    copied,
		MIMEType: mimeType,
		Ext:      ext,
		Width:    width,
		Height:   height,
		SHA256:   hex.EncodeToString(sum[:]),
	}, nil
}

func checkImageDimensions(width, height, maxDimension int, maxPixels int64) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("invalid image dimensions %dx%d", width, height)
	}
	if width > maxDimension || height > maxDimension {
		return fmt.Errorf("image dimensions %dx%d exceed maximum side limit %d", width, height, maxDimension)
	}
	pixels := int64(width) * int64(height)
	if pixels <= 0 || pixels > maxPixels {
		return fmt.Errorf("image pixel count %d exceeds maximum pixel limit %d", pixels, maxPixels)
	}
	return nil
}

func isRIFFWebPHeader(raw []byte) bool {
	return len(raw) >= 12 &&
		raw[0] == 'R' && raw[1] == 'I' && raw[2] == 'F' && raw[3] == 'F' &&
		raw[8] == 'W' && raw[9] == 'E' && raw[10] == 'B' && raw[11] == 'P'
}

// parseAndVerifyWebP 解析 RIFF+WEBP 容器并校验 VP8 / VP8L / VP8X 帧头与块边界完整性。
func parseAndVerifyWebP(raw []byte) (width, height int, err error) {
	if len(raw) < 20 {
		return 0, 0, fmt.Errorf("truncated WebP container")
	}
	riffSize := uint64(binary.LittleEndian.Uint32(raw[4:8]))
	if riffSize < 12 || riffSize+8 > uint64(len(raw)) {
		return 0, 0, fmt.Errorf("corrupt WebP RIFF size")
	}
	riffEnd := int(riffSize + 8)

	offset := 12
	gotDimensions := false
	hasBitstream := false
	sawVP8X := false

	for offset < riffEnd {
		if offset+8 > riffEnd {
			return 0, 0, fmt.Errorf("truncated WebP chunk header")
		}
		fourCC := string(raw[offset : offset+4])
		chunkLen := uint64(binary.LittleEndian.Uint32(raw[offset+4 : offset+8]))
		if uint64(offset)+8+chunkLen > uint64(riffEnd) {
			return 0, 0, fmt.Errorf("truncated WebP chunk payload")
		}
		chunk := raw[offset+8 : offset+8+int(chunkLen)]

		switch fourCC {
		case "VP8 ":
			if len(chunk) < 10 {
				return 0, 0, fmt.Errorf("truncated VP8 keyframe header")
			}
			frameTag := uint32(chunk[0]) | uint32(chunk[1])<<8 | uint32(chunk[2])<<16
			if (frameTag & 1) != 0 {
				return 0, 0, fmt.Errorf("VP8 chunk is not a keyframe")
			}
			if chunk[3] != 0x9d || chunk[4] != 0x01 || chunk[5] != 0x2a {
				return 0, 0, fmt.Errorf("invalid VP8 start code")
			}
			w := int(binary.LittleEndian.Uint16(chunk[6:8]) & 0x3fff)
			h := int(binary.LittleEndian.Uint16(chunk[8:10]) & 0x3fff)
			if !gotDimensions {
				width, height = w, h
				gotDimensions = true
			}
			hasBitstream = true

		case "VP8L":
			if len(chunk) < 5 || chunk[0] != 0x2f {
				return 0, 0, fmt.Errorf("invalid VP8L lossless signature")
			}
			bits := binary.LittleEndian.Uint32(chunk[1:5])
			w := int(bits&0x3fff) + 1
			h := int((bits>>14)&0x3fff) + 1
			if !gotDimensions {
				width, height = w, h
				gotDimensions = true
			}
			hasBitstream = true

		case "VP8X":
			if offset != 12 || len(chunk) != 10 {
				return 0, 0, fmt.Errorf("invalid VP8X extended header")
			}
			w := (int(chunk[4]) | int(chunk[5])<<8 | int(chunk[6])<<16) + 1
			h := (int(chunk[7]) | int(chunk[8])<<8 | int(chunk[9])<<16) + 1
			width, height = w, h
			gotDimensions = true
			sawVP8X = true

		case "ANMF":
			if len(chunk) < 16 {
				return 0, 0, fmt.Errorf("truncated WebP ANMF frame")
			}
			hasBitstream = true
		}

		step := int(chunkLen)
		if step%2 == 1 && offset+8+step < riffEnd {
			step++
		}
		offset += 8 + step
	}

	if !gotDimensions || !hasBitstream {
		if sawVP8X && !hasBitstream {
			return 0, 0, fmt.Errorf("VP8X WebP missing image bitstream chunk")
		}
		return 0, 0, fmt.Errorf("WebP missing valid image frame")
	}
	return width, height, nil
}

func sanitizeModelLabel(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) > 80 {
		trimmed = trimmed[:80]
	}
	return sanitizePublicErrorMessage(trimmed)
}

func sanitizeFileName(raw string, fallback string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	trimmed = strings.ReplaceAll(trimmed, "\\", "/")
	if idx := strings.LastIndex(trimmed, "/"); idx >= 0 {
		trimmed = trimmed[idx+1:]
	}
	if trimmed == "" || len(trimmed) > 128 {
		return fallback
	}
	return trimmed
}

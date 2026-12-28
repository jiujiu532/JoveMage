package chatgpt

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
)

// preparedInputImage 表示通过本地格式校验（并在需要时完成蒙版合成）后的参考图。
type preparedInputImage struct {
	Bytes       []byte
	ContentType string
	FileName    string
	Width       int
	Height      int
}

// prepareEditImages 在任何出站请求发出前校验所有参考图与可选蒙版（Mask）。
// 若缺参考图、图像损坏、格式不支持或 Mask 与首张参考图尺寸不一致，立即返回 400 *media.ServiceError（0 出站），
// 绝不静默忽略损坏/不匹配的 Mask 退回原图。
func prepareEditImages(req channels.EditRequest) ([]preparedInputImage, error) {
	rawList := make([]channels.InputImage, 0, max(1, len(req.Images)))
	if len(req.Images) > 0 {
		rawList = append(rawList, req.Images...)
	} else if len(req.ImageBytes) > 0 {
		rawList = append(rawList, channels.InputImage{
			Bytes:       req.ImageBytes,
			ContentType: req.ContentType,
			FileName:    "image.png",
		})
	}

	if len(rawList) == 0 {
		return nil, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeMissingImage,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "at least one reference image is required for image editing",
		}
	}

	if len(rawList) > media.DefaultMaxInputImages {
		return nil, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidImage,
			Type:       media.ErrTypeInvalidRequest,
			Message:    fmt.Sprintf("too many reference images (maximum %d)", media.DefaultMaxInputImages),
		}
	}

	var totalBytes int64
	prepared := make([]preparedInputImage, 0, len(rawList))
	for idx, item := range rawList {
		if len(item.Bytes) == 0 {
			return nil, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeInvalidImage,
				Type:       media.ErrTypeInvalidRequest,
				Message:    fmt.Sprintf("reference image[%d] is empty", idx),
			}
		}
		totalBytes += int64(len(item.Bytes))
		if totalBytes > media.DefaultMaxTotalImageBytes {
			return nil, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeInvalidImage,
				Type:       media.ErrTypeInvalidRequest,
				Message:    "total input image payload exceeds maximum allowed size",
			}
		}
		valid, err := media.ValidateImageBytes(
			item.Bytes,
			media.DefaultMaxSingleImageBytes,
			media.DefaultMaxImageDimension,
			media.DefaultMaxImagePixels,
		)
		if err != nil {
			return nil, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeInvalidImage,
				Type:       media.ErrTypeInvalidRequest,
				Message:    fmt.Sprintf("reference image[%d] is invalid: %s", idx, err.Error()),
			}
		}
		prepared = append(prepared, preparedInputImage{
			Bytes:       valid.Bytes,
			ContentType: valid.MIMEType,
			FileName:    normalizeUploadFileName(item.FileName, idx, valid.Ext),
			Width:       valid.Width,
			Height:      valid.Height,
		})
	}

	if req.Mask != nil {
		if len(req.Mask.Bytes) == 0 {
			return nil, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeInvalidImage,
				Type:       media.ErrTypeInvalidRequest,
				Message:    "mask image is empty",
			}
		}
		totalBytes += int64(len(req.Mask.Bytes))
		if totalBytes > media.DefaultMaxTotalImageBytes {
			return nil, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeInvalidImage,
				Type:       media.ErrTypeInvalidRequest,
				Message:    "total input image payload exceeds maximum allowed size",
			}
		}
		if _, err := media.ValidateImageBytes(
			req.Mask.Bytes,
			media.DefaultMaxSingleImageBytes,
			media.DefaultMaxImageDimension,
			media.DefaultMaxImagePixels,
		); err != nil {
			return nil, &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeInvalidImage,
				Type:       media.ErrTypeInvalidRequest,
				Message:    fmt.Sprintf("mask image is invalid: %s", err.Error()),
			}
		}

		composited, width, height, compErr := compositeMaskToPNG(prepared[0].Bytes, req.Mask.Bytes)
		if compErr != nil {
			return nil, compErr
		}
		prepared[0] = preparedInputImage{
			Bytes:       composited,
			ContentType: "image/png",
			FileName:    ensurePNGFileName(prepared[0].FileName),
			Width:       width,
			Height:      height,
		}
	}

	return prepared, nil
}

// compositeMaskToPNG 使用纯 Go 标准库解码首张参考图与 Mask，核对尺寸一致后将 Mask 灰度/Alpha
// 合成到参考图透明度通道并编码为 PNG。任何解码错误或尺寸失配均返回 400 invalid_image。
func compositeMaskToPNG(sourceBytes, maskBytes []byte) ([]byte, int, int, *media.ServiceError) {
	srcImg, _, err := image.Decode(bytes.NewReader(sourceBytes))
	if err != nil {
		return nil, 0, 0, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidImage,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "primary reference image cannot be decoded for mask compositing: " + err.Error(),
		}
	}
	maskImg, _, err := image.Decode(bytes.NewReader(maskBytes))
	if err != nil {
		return nil, 0, 0, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidImage,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "mask image cannot be decoded: " + err.Error(),
		}
	}

	srcBounds := srcImg.Bounds()
	maskBounds := maskImg.Bounds()
	width, height := srcBounds.Dx(), srcBounds.Dy()
	if width <= 0 || height <= 0 || width != maskBounds.Dx() || height != maskBounds.Dy() {
		return nil, 0, 0, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidImage,
			Type:       media.ErrTypeInvalidRequest,
			Message: fmt.Sprintf(
				"mask dimensions %dx%d do not match primary reference image dimensions %dx%d",
				maskBounds.Dx(), maskBounds.Dy(), width, height,
			),
		}
	}

	// 检测 Mask 是纯黑底 Alpha 挖空蒙版（RGB 全 0、仅 Alpha 区分保留与编辑区）还是灰度/彩色+Alpha 蒙版。
	hasNonZeroLuma := false
	minA := uint32(0xffff)
	maxA := uint32(0)
	for dy := 0; dy < height; dy++ {
		for dx := 0; dx < width; dx++ {
			mc := maskImg.At(maskBounds.Min.X+dx, maskBounds.Min.Y+dy)
			_, _, _, a := mc.RGBA()
			if a < minA {
				minA = a
			}
			if a > maxA {
				maxA = a
			}
			if !hasNonZeroLuma {
				if color.GrayModel.Convert(mc).(color.Gray).Y > 0 {
					hasNonZeroLuma = true
				}
			}
		}
	}
	usePureAlpha := !hasNonZeroLuma && minA < maxA

	output := image.NewNRGBA(image.Rect(0, 0, width, height))
	for dy := 0; dy < height; dy++ {
		for dx := 0; dx < width; dx++ {
			sc := color.NRGBAModel.Convert(srcImg.At(srcBounds.Min.X+dx, srcBounds.Min.Y+dy)).(color.NRGBA)
			mc := maskImg.At(maskBounds.Min.X+dx, maskBounds.Min.Y+dy)
			var maskAlpha uint8
			if usePureAlpha {
				_, _, _, a := mc.RGBA()
				maskAlpha = uint8(a >> 8)
			} else {
				maskAlpha = color.GrayModel.Convert(mc).(color.Gray).Y
			}
			combinedAlpha := uint8((uint32(sc.A)*uint32(maskAlpha) + 127) / 255)
			output.SetNRGBA(dx, dy, color.NRGBA{
				R: sc.R,
				G: sc.G,
				B: sc.B,
				A: combinedAlpha,
			})
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, output); err != nil {
		return nil, 0, 0, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidImage,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "failed to encode composited mask PNG: " + err.Error(),
		}
	}
	return buf.Bytes(), width, height, nil
}

func normalizeUploadFileName(rawName string, idx int, defaultExt string) string {
	ext := strings.TrimSpace(defaultExt)
	if ext == "" {
		ext = ".png"
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	base := strings.TrimSpace(filepath.Base(rawName))
	if base == "" || base == "." || base == "/" || base == `\` {
		return fmt.Sprintf("image-%d%s", idx, ext)
	}
	var clean strings.Builder
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			clean.WriteRune(r)
		}
	}
	name := strings.Trim(clean.String(), ".")
	if name == "" {
		return fmt.Sprintf("image-%d%s", idx, ext)
	}
	if filepath.Ext(name) == "" {
		name += ext
	}
	return name
}

func ensurePNGFileName(fileName string) string {
	trimmed := strings.TrimSpace(fileName)
	if trimmed == "" {
		return "image-0.png"
	}
	ext := filepath.Ext(trimmed)
	if ext == "" {
		return trimmed + ".png"
	}
	return strings.TrimSuffix(trimmed, ext) + ".png"
}

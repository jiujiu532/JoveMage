package firefly

import (
	"encoding/json"
	"strings"

	"github.com/jiujiu532/jovemage/internal/channels"
)

func BuildText2ImagePayload(model ImageModel, prompt string, n int, quality string, seeds []int) (map[string]any, error) {
	if strings.TrimSpace(model.ModelID) == "" || strings.TrimSpace(model.ModelVersion) == "" {
		return nil, ValidationError("model_info missing modelId/modelVersion")
	}
	promptText := strings.TrimSpace(prompt)
	if promptText == "" {
		return nil, ValidationError("prompt is required")
	}
	if model.Width <= 0 || model.Height <= 0 {
		return nil, ValidationError("model_info missing positive width/height")
	}
	count := n
	if count < 1 {
		count = 1
	}
	seedList := seeds
	if len(seedList) == 0 {
		seedList = []int{1}
	}
	if model.GPTFamily() {
		return map[string]any{
			"modelId":        model.ModelID,
			"modelVersion":   model.ModelVersion,
			"n":              count,
			"prompt":         promptText,
			"seeds":          seedList,
			"output":         map[string]any{"storeInputs": true},
			"referenceBlobs": []any{},
			"generationMetadata": map[string]any{
				"module":    "text2image",
				"submodule": "ff-image-generate",
			},
			"modelSpecificPayload": map[string]any{
				"size": strconvWH(model.Width, model.Height),
			},
			"outputResolution": model.OutputResolution,
			"generationSettings": map[string]any{
				"detailLevel": gptDetailLevel(quality),
			},
			"size":         map[string]any{"width": model.Width, "height": model.Height},
			"skipCai":      false,
			"addWatermark": false,
		}, nil
	}
	payload := map[string]any{
		"modelId":        model.ModelID,
		"modelVersion":   model.ModelVersion,
		"n":              count,
		"prompt":         promptText,
		"size":           map[string]any{"width": model.Width, "height": model.Height},
		"seeds":          seedList,
		"groundSearch":   false,
		"skipCai":        false,
		"addWatermark":   false,
		"output":         map[string]any{"storeInputs": true},
		"referenceBlobs": []any{},
		"generationMetadata": map[string]any{
			"module":    "text2image",
			"submodule": "ff-image-generate",
		},
		"modelSpecificPayload": map[string]any{
			"parameters": map[string]any{"addWatermark": false},
		},
	}
	if model.AspectRatio != "" && strings.ToLower(model.AspectRatio) != "auto" {
		msp := payload["modelSpecificPayload"].(map[string]any)
		msp["aspectRatio"] = RatioToColon(model.AspectRatio)
	}
	return payload, nil
}

func BuildImage2ImagePayload(model ImageModel, prompt string, referenceIDs []string, n int, quality string, seeds []int) (map[string]any, error) {
	ids := cleanIDs(referenceIDs)
	if len(ids) == 0 {
		return nil, ValidationError("reference_image_ids is required")
	}
	payload, err := BuildText2ImagePayload(model, prompt, n, quality, seeds)
	if err != nil {
		return nil, err
	}
	usage := "general"
	if model.GPTFamily() {
		usage = "subject"
	}
	payload["generationMetadata"] = map[string]any{
		"module":    "image2image",
		"submodule": "ff-image-generate",
	}
	blobs := make([]any, 0, len(ids))
	for _, id := range ids {
		blobs = append(blobs, map[string]any{"id": id, "usage": usage})
	}
	payload["referenceBlobs"] = blobs
	return payload, nil
}

func BuildVideoPayload(model VideoModel, prompt string, referenceIDs []string, negative string) (map[string]any, error) {
	if strings.TrimSpace(model.Engine) == "" && strings.TrimSpace(model.ModelID) == "" {
		return nil, ValidationError("video model_info is required")
	}
	ids := cleanIDs(referenceIDs)
	if len(ids) > model.MaxInputImages && model.MaxInputImages > 0 {
		ids = ids[:model.MaxInputImages]
	}
	size := map[string]any{"width": model.Width, "height": model.Height}
	if model.Width <= 0 {
		size["width"] = 1280
	}
	if model.Height <= 0 {
		size["height"] = 720
	}
	duration := model.Duration
	if duration < 1 {
		duration = 4
	}
	aspect := RatioToColon(firstNonEmpty(model.AspectRatio, model.Ratio, "16:9"))
	seed := 1
	engine := strings.ToLower(model.Engine)
	switch engine {
	case "veo31-standard", "veo31-fast":
		payload := map[string]any{
			"n":              1,
			"seeds":          []int{seed},
			"modelId":        "veo",
			"modelVersion":   firstNonEmpty(model.ModelVersion, "3.1-generate"),
			"output":         map[string]any{"storeInputs": true},
			"prompt":         prompt,
			"size":           size,
			"generateAudio":  model.GenerateAudio,
			"referenceBlobs": []any{},
			"generationMetadata": map[string]any{
				"module": "text2video",
			},
			"modelSpecificPayload": map[string]any{
				"parameters": map[string]any{
					"durationSeconds": duration,
					"aspectRatio":     aspect,
					"addWaterMark":    false,
				},
			},
		}
		if len(ids) > 0 {
			if engine == "veo31-standard" && model.ReferenceMode == "image" {
				blobs := make([]any, 0, len(ids))
				for _, id := range ids {
					blobs = append(blobs, map[string]any{"id": id, "usage": "asset"})
				}
				payload["referenceBlobs"] = blobs
			} else {
				blobs := make([]any, 0, len(ids))
				for i, id := range ids {
					blobs = append(blobs, map[string]any{"id": id, "usage": "general", "promptReference": i + 1})
				}
				payload["referenceBlobs"] = blobs
			}
		}
		return payload, nil
	case "kling-o3", "kling3":
		module := "text2video"
		if len(ids) > 0 {
			module = "image2video"
		}
		blobs := make([]any, 0, len(ids))
		for i, id := range ids {
			blobs = append(blobs, map[string]any{"id": id, "usage": "frame", "order": i + 1})
		}
		return map[string]any{
			"n":             1,
			"seeds":         []int{seed},
			"modelId":       "kling",
			"modelVersion":  firstNonEmpty(model.ModelVersion, "kling_v3_standard_i2v"),
			"output":        map[string]any{"storeInputs": true},
			"prompt":        prompt,
			"size":          size,
			"generateAudio": model.GenerateAudio,
			"generationMetadata": map[string]any{
				"module": module,
			},
			"duration":           duration,
			"generationSettings": map[string]any{"aspectRatio": aspect},
			"referenceBlobs":     blobs,
		}, nil
	default:
		soraPromptObj := map[string]any{
			"id":           1,
			"duration_sec": duration,
			"prompt_text":  prompt,
		}
		if strings.TrimSpace(negative) != "" {
			soraPromptObj["negative_prompt"] = negative
		}
		soraPrompt, _ := json.Marshal(soraPromptObj)
		payload := map[string]any{
			"n":            1,
			"seeds":        []int{seed},
			"modelId":      "sora",
			"modelVersion": firstNonEmpty(model.ModelVersion, "sora-2"),
			"size":         size,
			"duration":     duration,
			"fps":          24,
			"prompt":       string(soraPrompt),
			"generationMetadata": map[string]any{
				"module": "text2video",
			},
			"model":                 firstNonEmpty(model.UpstreamModel, "openai:firefly:colligo:sora2"),
			"generateAudio":         model.GenerateAudio,
			"generateLoop":          false,
			"transparentBackground": false,
			"seed":                  "1",
			"locale":                "en-US",
			"camera": map[string]any{
				"angle":       "none",
				"shotSize":    "none",
				"motion":      nil,
				"promptStyle": nil,
			},
			"negativePrompt":             negative,
			"jobMode":                    "standard",
			"debugGenerationEndpoint":    "",
			"referenceBlobs":             []any{},
			"referenceFrames":            []any{},
			"referenceVideo":             nil,
			"cameraMotionReferenceVideo": nil,
			"characterReference":         nil,
			"editReferenceVideo":         nil,
			"output":                     map[string]any{"storeInputs": true},
		}
		if len(ids) > 0 {
			payload["referenceBlobs"] = []any{
				map[string]any{"id": ids[0], "usage": "general", "promptReference": 1},
			}
			payload["referenceFrames"] = []any{map[string]any{"localBlobRef": ids[0]}, nil}
		}
		return payload, nil
	}
}

func ValidateImageRequest(req channels.ImageRequest) error {
	if strings.TrimSpace(req.Prompt) == "" {
		return ValidationError("prompt is required")
	}
	if _, err := ResolveImageModel(req.Model, req.Size); err != nil {
		return err
	}
	return nil
}

func ValidateEditRequest(req channels.EditRequest) error {
	if err := ValidateImageRequest(req.ImageRequest); err != nil {
		return err
	}
	if len(cleanIDs(req.ReferenceIDs)) == 0 && len(req.ImageBytes) == 0 {
		return ValidationError("reference_image_ids is required")
	}
	return nil
}

func ValidateVideoRequest(req channels.VideoRequest) error {
	if strings.TrimSpace(req.Prompt) == "" {
		return ValidationError("prompt is required")
	}
	if _, err := ResolveVideoModel(req.Model, req.Size); err != nil {
		return err
	}
	return nil
}

func gptDetailLevel(quality string) int {
	switch strings.ToLower(strings.TrimSpace(quality)) {
	case "high":
		return 5
	case "medium", "":
		return 3
	default:
		return 1
	}
}

func strconvWH(w, h int) string {
	return itoa(w) + "x" + itoa(h)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func cleanIDs(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if text := strings.TrimSpace(value); text != "" {
			out = append(out, text)
		}
	}
	return out
}

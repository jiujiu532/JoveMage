package openai

// Error envelope matching OpenAI style.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

type ErrorDetail struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
	Param   string `json:"param,omitempty"`
}

// ImagesGenerationsRequest is a subset of OpenAI Images API.
// Extra fields are accepted for quality/resolution mapping.
type ImagesGenerationsRequest struct {
	Prompt  string `json:"prompt"`
	Model   string `json:"model,omitempty"`
	N       int    `json:"n,omitempty"`
	Size    string `json:"size,omitempty"`    // OpenAI: 1024x1024 / 1792x1024 ... or ratio 1:1
	Quality string `json:"quality,omitempty"` // standard|hd  or low|medium|high
	// ResponseFormat: url | b64_json
	ResponseFormat string `json:"response_format,omitempty"`
	// User is ignored but accepted for compatibility.
	User string `json:"user,omitempty"`

	// Non-standard extensions (also accepted via query-style aliases)
	Resolution string `json:"resolution,omitempty"` // 1K|2K|4K
	Provider   string `json:"provider,omitempty"`
	Scene      string `json:"scene,omitempty"` // text-to-image | image-to-image
}

// ImagesEditsRequest for /v1/images/edits (multipart).
// Parsed manually from form fields.
type ImagesEditsRequest struct {
	Prompt         string
	Model          string
	N              int
	Size           string
	Quality        string
	ResponseFormat string
	Resolution     string
	Provider       string
}

type ImageData struct {
	URL     string `json:"url,omitempty"`
	B64JSON string `json:"b64_json,omitempty"`
	// RevisedPrompt is optional OpenAI field; leave empty.
	RevisedPrompt string `json:"revised_prompt,omitempty"`
}

type ImagesResponse struct {
	Created int64       `json:"created"`
	Data    []ImageData `json:"data"`
}

// ModelsList for GET /v1/models
type ModelsList struct {
	Object string       `json:"object"`
	Data   []ModelEntry `json:"data"`
}

type ModelEntry struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

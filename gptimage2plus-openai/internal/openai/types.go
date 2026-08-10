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
type ImagesGenerationsRequest struct {
	Prompt         string `json:"prompt"`
	Model          string `json:"model,omitempty"`
	N              int    `json:"n,omitempty"`
	Size           string `json:"size,omitempty"`    // 1024x1024 | 1024x1536 | 1536x1024 | auto | ratio aliases
	Quality        string `json:"quality,omitempty"` // standard|hd  or low|medium|high
	ResponseFormat string `json:"response_format,omitempty"`
	User           string `json:"user,omitempty"`

	// Non-standard extensions
	ToolSlug   string `json:"tool_slug,omitempty"`  // text-to-image | logo-generator ...
	Background string `json:"background,omitempty"` // transparent etc.
}

type ImageData struct {
	URL           string `json:"url,omitempty"`
	B64JSON       string `json:"b64_json,omitempty"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
}

type ImagesResponse struct {
	Created int64       `json:"created"`
	Data    []ImageData `json:"data"`
}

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

package client

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/jiujiu532/kie-openai/internal/config"
	"github.com/jiujiu532/kie-openai/internal/models"
)

// Client talks to kie.ai Market Jobs API with a single API key.
type Client struct {
	cfg    config.Config
	http   *http.Client
	apiKey string
}

func New(cfg config.Config, apiKey string) *Client {
	return &Client{
		cfg:    cfg,
		apiKey: apiKey,
		http: &http.Client{
			Timeout: cfg.HTTPTimeout,
		},
	}
}

func (c *Client) APIKey() string { return c.apiKey }

// ---- envelopes ----

type apiEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

// CreateTaskRequest is POST /api/v1/jobs/createTask body.
type CreateTaskRequest struct {
	Model       string         `json:"model"`
	CallBackURL string         `json:"callBackUrl,omitempty"`
	Input       map[string]any `json:"input"`
}

type CreateTaskData struct {
	TaskID string `json:"taskId"`
}

// TaskRecord is GET /api/v1/jobs/recordInfo data.
type TaskRecord struct {
	TaskID       string `json:"taskId"`
	Model        string `json:"model"`
	State        string `json:"state"`
	Param        string `json:"param"`
	ResultJSON   string `json:"resultJson"`
	FailCode     string `json:"failCode"`
	FailMsg      string `json:"failMsg"`
	CostTime     int64  `json:"costTime"`
	CompleteTime int64  `json:"completeTime"`
	CreateTime   int64  `json:"createTime"`
}

// BizError is non-200 code from kie.
type BizError struct {
	Code    int
	Message string
	KeyHint string // last 6 of key for logs
}

func (e *BizError) Error() string {
	if e.KeyHint != "" {
		return fmt.Sprintf("kie code=%d key=...%s: %s", e.Code, e.KeyHint, e.Message)
	}
	return fmt.Sprintf("kie code=%d: %s", e.Code, e.Message)
}

// GetCredits returns remaining credits for this key.
func (c *Client) GetCredits(ctx context.Context) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.BaseURL+"/api/v1/chat/credit", nil)
	if err != nil {
		return 0, err
	}
	c.auth(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return 0, fmt.Errorf("credits decode: %w (%s)", err, truncate(string(raw), 200))
	}
	if env.Code != 200 {
		return 0, &BizError{Code: env.Code, Message: first(env.Msg, "credits error"), KeyHint: keyHint(c.apiKey)}
	}
	// data is integer
	var n int
	if err := json.Unmarshal(env.Data, &n); err != nil {
		// sometimes nested
		var obj struct {
			Credits int `json:"credits"`
			Credit  int `json:"credit"`
		}
		if err2 := json.Unmarshal(env.Data, &obj); err2 != nil {
			return 0, fmt.Errorf("credits data: %w", err)
		}
		if obj.Credits != 0 {
			return obj.Credits, nil
		}
		return obj.Credit, nil
	}
	return n, nil
}

// CreateTask submits a generation job.
func (c *Client) CreateTask(ctx context.Context, model string, input map[string]any) (string, error) {
	body := CreateTaskRequest{Model: model, Input: input}
	var data CreateTaskData
	if err := c.postJSON(ctx, c.cfg.BaseURL+"/api/v1/jobs/createTask", body, &data); err != nil {
		return "", err
	}
	if data.TaskID == "" {
		return "", fmt.Errorf("createTask returned empty taskId")
	}
	return data.TaskID, nil
}

// GetTask fetches task status.
func (c *Client) GetTask(ctx context.Context, taskID string) (*TaskRecord, error) {
	url := c.cfg.BaseURL + "/api/v1/jobs/recordInfo?taskId=" + urlQueryEscape(taskID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	c.auth(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("recordInfo decode: %w (%s)", err, truncate(string(raw), 200))
	}
	if env.Code != 200 {
		return nil, &BizError{Code: env.Code, Message: first(env.Msg, "recordInfo error"), KeyHint: keyHint(c.apiKey)}
	}
	var rec TaskRecord
	if err := json.Unmarshal(env.Data, &rec); err != nil {
		return nil, fmt.Errorf("recordInfo data: %w", err)
	}
	return &rec, nil
}

// WaitTask polls until success/fail or timeout.
func (c *Client) WaitTask(ctx context.Context, taskID string) (*TaskRecord, error) {
	deadline := time.Now().Add(c.cfg.PollTimeout)
	ticker := time.NewTicker(c.cfg.PollInterval)
	defer ticker.Stop()

	for {
		rec, err := c.GetTask(ctx, taskID)
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(rec.State) {
		case "success", "fail":
			return rec, nil
		}
		if time.Now().After(deadline) {
			return rec, fmt.Errorf("poll timeout after %s (last state=%s taskId=%s)", c.cfg.PollTimeout, rec.State, taskID)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// ResultURLs extracts image URLs from a successful task.
func ResultURLs(rec *TaskRecord) []string {
	if rec == nil || strings.TrimSpace(rec.ResultJSON) == "" {
		return nil
	}
	var obj struct {
		ResultURLs []string `json:"resultUrls"`
		// occasional variants
		URLs   []string `json:"urls"`
		Images []string `json:"images"`
	}
	if err := json.Unmarshal([]byte(rec.ResultJSON), &obj); err != nil {
		// maybe nested string
		var s string
		if err2 := json.Unmarshal([]byte(rec.ResultJSON), &s); err2 == nil {
			_ = json.Unmarshal([]byte(s), &obj)
		}
	}
	out := append([]string{}, obj.ResultURLs...)
	out = append(out, obj.URLs...)
	out = append(out, obj.Images...)
	return uniqueNonEmpty(out)
}

// UploadBase64 uploads image bytes via kie file upload API, returns download URL.
func (c *Client) UploadBase64(ctx context.Context, filename string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("empty image data")
	}
	mime := sniffMIME(filename, data)
	b64 := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
	if filename == "" {
		filename = "image.png"
	}
	payload := map[string]any{
		"base64Data": b64,
		"uploadPath": "images/openai-proxy",
		"fileName":   path.Base(filename),
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.UploadURL+"/api/file-base64-upload", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	c.auth(req)
	req.Header.Set("Content-Type", "application/json")
	// upload host may need longer timeout
	cli := &http.Client{Timeout: maxDuration(c.cfg.HTTPTimeout, 120*time.Second)}
	resp, err := cli.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))

	var env struct {
		Success bool   `json:"success"`
		Code    int    `json:"code"`
		Msg     string `json:"msg"`
		Data    struct {
			DownloadURL string `json:"downloadUrl"`
			FileName    string `json:"fileName"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return "", fmt.Errorf("upload decode: %w (%s)", err, truncate(string(raw), 200))
	}
	if env.Code != 200 && !env.Success {
		return "", &BizError{Code: env.Code, Message: first(env.Msg, "upload failed"), KeyHint: keyHint(c.apiKey)}
	}
	if env.Data.DownloadURL == "" {
		return "", fmt.Errorf("upload returned empty downloadUrl: %s", truncate(string(raw), 300))
	}
	return env.Data.DownloadURL, nil
}

// BuildInput constructs the createTask input map for a model family.
func BuildInput(spec models.Spec, prompt, aspect, resolution, outputFmt string, imageURLs []string, i2i bool) (map[string]any, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return nil, fmt.Errorf("prompt is required")
	}
	resolution = models.ClampResolution(resolution, spec.MaxResolution)
	if aspect == "" {
		aspect = "1:1"
	}
	in := map[string]any{
		"prompt": prompt,
	}
	// aspect_ratio
	if aspect != "" {
		in["aspect_ratio"] = aspect
	}
	// resolution (all families support it)
	if resolution != "" {
		in["resolution"] = resolution
	}
	if spec.SupportsOutputFormat {
		fmtName := strings.ToLower(outputFmt)
		if fmtName != "png" && fmtName != "jpg" && fmtName != "jpeg" {
			fmtName = "png"
		}
		if fmtName == "jpeg" {
			fmtName = "jpg"
		}
		in["output_format"] = fmtName
	}
	if spec.SupportsNSFWChecker {
		in["nsfw_checker"] = false
	}

	if i2i {
		if len(imageURLs) == 0 {
			return nil, fmt.Errorf("image-to-image requires at least one image url")
		}
		if len(imageURLs) > spec.MaxImages {
			imageURLs = imageURLs[:spec.MaxImages]
		}
		switch spec.ImageField {
		case models.FieldImageInput:
			in["image_input"] = imageURLs
		default:
			in["input_urls"] = imageURLs
		}
	} else if len(imageURLs) > 0 {
		// nano banana t2i also accepts optional image_input as refs
		if spec.ImageField == models.FieldImageInput {
			in["image_input"] = imageURLs
		}
	} else if spec.ImageField == models.FieldImageInput {
		// docs example always includes image_input: []
		in["image_input"] = []string{}
	}
	return in, nil
}

// FetchBytes downloads a URL for b64_json.
func (c *Client) FetchBytes(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("fetch image status %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}

func (c *Client) auth(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
}

func (c *Client) postJSON(ctx context.Context, url string, payload any, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	c.auth(req)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("createTask decode: %w (%s)", err, truncate(string(raw), 200))
	}
	if env.Code != 200 {
		return &BizError{Code: env.Code, Message: first(env.Msg, "createTask error"), KeyHint: keyHint(c.apiKey)}
	}
	if out == nil || len(env.Data) == 0 || string(env.Data) == "null" {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("createTask data: %w", err)
	}
	return nil
}

func sniffMIME(filename string, data []byte) string {
	ext := strings.ToLower(path.Ext(filename))
	switch ext {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".png":
		return "image/png"
	}
	if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 {
		return "image/jpeg"
	}
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp"
	}
	return "image/png"
}

func keyHint(k string) string {
	if len(k) <= 6 {
		return k
	}
	return k[len(k)-6:]
}

func first(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func uniqueNonEmpty(in []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func urlQueryEscape(s string) string {
	// task ids are usually safe; still escape
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.', r == '~':
			b.WriteRune(r)
		default:
			b.WriteString(fmt.Sprintf("%%%02X", r))
		}
	}
	return b.String()
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/gptimage2-openai/internal/config"
)

const sessionCookieName = "__Secure-better-auth.session_token"

// Client talks to gptimage2.im with session cookie auth.
type Client struct {
	cfg    config.Config
	http   *http.Client
	mu     sync.Mutex
	authed bool
}

func New(cfg config.Config) (*Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	c := &Client{
		cfg: cfg,
		http: &http.Client{
			Timeout: cfg.HTTPTimeout,
			Jar:     jar,
		},
	}
	if tok := strings.TrimSpace(cfg.SessionToken); tok != "" {
		if err := c.injectSession(tok); err != nil {
			return nil, err
		}
		c.authed = true
	}
	return c, nil
}

func (c *Client) injectSession(token string) error {
	u, err := url.Parse(c.cfg.BaseURL)
	if err != nil {
		return err
	}
	c.http.Jar.SetCookies(u, []*http.Cookie{{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
	}})
	return nil
}

// EnsureAuth logs in if needed.
func (c *Client) EnsureAuth(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.authed {
		// cheap session probe
		if ok, _ := c.sessionOK(ctx); ok {
			return nil
		}
		c.authed = false
	}

	if tok := strings.TrimSpace(c.cfg.SessionToken); tok != "" {
		if err := c.injectSession(tok); err != nil {
			return err
		}
		if ok, _ := c.sessionOK(ctx); ok {
			c.authed = true
			return nil
		}
	}

	email := strings.TrimSpace(c.cfg.Email)
	pass := c.cfg.Password
	if email == "" || pass == "" {
		return fmt.Errorf("not authenticated: set GPTIMAGE2_EMAIL/PASSWORD or GPTIMAGE2_SESSION_TOKEN")
	}
	if err := c.signIn(ctx, email, pass); err != nil {
		// try sign-up then sign-in
		if err2 := c.signUp(ctx, email, pass); err2 != nil {
			return fmt.Errorf("sign-in failed: %w; sign-up failed: %v", err, err2)
		}
		if err := c.signIn(ctx, email, pass); err != nil {
			return fmt.Errorf("sign-in after sign-up failed: %w", err)
		}
	}
	c.authed = true
	return nil
}

func (c *Client) sessionOK(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.BaseURL+"/api/auth/get-session", nil)
	if err != nil {
		return false, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return false, nil
	}
	s := strings.TrimSpace(string(body))
	return s != "" && s != "null", nil
}

func (c *Client) signIn(ctx context.Context, email, password string) error {
	payload := map[string]any{
		"email":    email,
		"password": password,
	}
	return c.postJSON(ctx, "/api/auth/sign-in/email", payload, nil)
}

func (c *Client) signUp(ctx context.Context, email, password string) error {
	payload := map[string]any{
		"email":    email,
		"password": password,
		"name":     strings.Split(email, "@")[0],
	}
	return c.postJSON(ctx, "/api/auth/sign-up/email", payload, nil)
}

// API envelope used by most business endpoints.
type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// GenerateOptions maps to gptimage2 options blob.
type GenerateOptions struct {
	Size       string   `json:"size,omitempty"`
	Resolution string   `json:"resolution,omitempty"`
	Quality    string   `json:"quality,omitempty"`
	N          int      `json:"n,omitempty"`
	ImageURLs  []string `json:"image_urls,omitempty"`
}

type GenerateRequest struct {
	MediaType string          `json:"mediaType"`
	Scene     string          `json:"scene"`
	Provider  string          `json:"provider"`
	Model     string          `json:"model"`
	Prompt    string          `json:"prompt"`
	Options   GenerateOptions `json:"options"`
	Credits   int             `json:"credits"`
}

type Task struct {
	ID          string `json:"id"`
	UserID      string `json:"userId"`
	MediaType   string `json:"mediaType"`
	Provider    string `json:"provider"`
	Model       string `json:"model"`
	Prompt      string `json:"prompt"`
	Scene       string `json:"scene"`
	Status      string `json:"status"`
	CostCredits int    `json:"costCredits"`
	TaskID      string `json:"taskId"`
	// options / taskInfo / taskResult may be JSON strings
	Options    json.RawMessage `json:"options"`
	TaskInfo   json.RawMessage `json:"taskInfo"`
	TaskResult json.RawMessage `json:"taskResult"`
}

type Credits struct {
	RemainingCredits int `json:"remainingCredits"`
}

func (c *Client) GetCredits(ctx context.Context) (*Credits, error) {
	if err := c.EnsureAuth(ctx); err != nil {
		return nil, err
	}
	var out Credits
	if err := c.postBiz(ctx, "/api/user/get-user-credits", map[string]any{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Generate(ctx context.Context, req GenerateRequest) (*Task, error) {
	if err := c.EnsureAuth(ctx); err != nil {
		return nil, err
	}
	var out Task
	if err := c.postBiz(ctx, "/api/ai/generate", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Query(ctx context.Context, taskID string) (*Task, error) {
	if err := c.EnsureAuth(ctx); err != nil {
		return nil, err
	}
	var out Task
	if err := c.postBiz(ctx, "/api/ai/query", map[string]any{"taskId": taskID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WaitTask polls until terminal status or timeout.
func (c *Client) WaitTask(ctx context.Context, taskID string) (*Task, error) {
	deadline := time.Now().Add(c.cfg.PollTimeout)
	ticker := time.NewTicker(c.cfg.PollInterval)
	defer ticker.Stop()

	// immediate first poll
	for {
		task, err := c.Query(ctx, taskID)
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(task.Status) {
		case "success", "failed", "canceled":
			return task, nil
		}
		if time.Now().After(deadline) {
			return task, fmt.Errorf("poll timeout after %s (last status=%s)", c.cfg.PollTimeout, task.Status)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// UploadImage uploads a local image and returns CDN URL.
func (c *Client) UploadImage(ctx context.Context, filename string, r io.Reader) (string, error) {
	if err := c.EnsureAuth(ctx); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("files", filename)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(part, r); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/api/storage/upload-image", &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Origin", c.cfg.BaseURL)
	req.Header.Set("Referer", c.cfg.BaseURL+"/zh/ai-image-generator")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("upload status %d: %s", resp.StatusCode, truncate(string(body), 300))
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return "", fmt.Errorf("upload decode: %w (%s)", err, truncate(string(body), 200))
	}
	if env.Code != 0 {
		return "", fmt.Errorf("upload: %s", env.Message)
	}
	var data struct {
		URLs []string `json:"urls"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		return "", err
	}
	if len(data.URLs) == 0 {
		return "", fmt.Errorf("upload returned no urls")
	}
	return data.URLs[0], nil
}

// ExtractImageURLs pulls CDN / upstream URLs from a finished task.
func ExtractImageURLs(task *Task) []string {
	if task == nil {
		return nil
	}
	// Prefer taskInfo.images[].imageUrl (platform CDN)
	if urls := fromTaskInfo(task.TaskInfo); len(urls) > 0 {
		return urls
	}
	// Fallback taskResult.results / result_data / images / output
	if urls := fromTaskResult(task.TaskResult); len(urls) > 0 {
		return urls
	}
	return nil
}

func fromTaskInfo(raw json.RawMessage) []string {
	obj, ok := unwrapJSON(raw)
	if !ok {
		return nil
	}
	var info struct {
		Images []struct {
			ImageURL string `json:"imageUrl"`
			URL      string `json:"url"`
		} `json:"images"`
	}
	if err := json.Unmarshal(obj, &info); err != nil {
		return nil
	}
	out := make([]string, 0, len(info.Images))
	for _, im := range info.Images {
		u := firstNonEmpty(im.ImageURL, im.URL)
		if u != "" {
			out = append(out, u)
		}
	}
	return out
}

func fromTaskResult(raw json.RawMessage) []string {
	obj, ok := unwrapJSON(raw)
	if !ok {
		return nil
	}
	var res struct {
		Results    []string `json:"results"`
		ResultData []struct {
			URL string `json:"url"`
		} `json:"result_data"`
		Images []any `json:"images"`
		Output any   `json:"output"`
		Data   any   `json:"data"`
	}
	if err := json.Unmarshal(obj, &res); err != nil {
		return nil
	}
	out := append([]string{}, res.Results...)
	for _, d := range res.ResultData {
		if d.URL != "" {
			out = append(out, d.URL)
		}
	}
	out = append(out, collectURLs(res.Images)...)
	out = append(out, collectURLs(res.Output)...)
	out = append(out, collectURLs(res.Data)...)
	return uniqueNonEmpty(out)
}

func unwrapJSON(raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false
	}
	// already object/array
	if raw[0] == '{' || raw[0] == '[' {
		return raw, true
	}
	// JSON string containing JSON
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, false
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, false
	}
	return json.RawMessage(s), true
}

func collectURLs(v any) []string {
	switch t := v.(type) {
	case nil:
		return nil
	case string:
		if looksURL(t) {
			return []string{t}
		}
		return nil
	case []any:
		var out []string
		for _, e := range t {
			out = append(out, collectURLs(e)...)
		}
		return out
	case map[string]any:
		for _, k := range []string{"url", "uri", "image", "src", "imageUrl", "image_url"} {
			if s, ok := t[k].(string); ok && looksURL(s) {
				return []string{s}
			}
		}
		return nil
	default:
		return nil
	}
}

func looksURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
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

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func (c *Client) postBiz(ctx context.Context, path string, payload any, out any) error {
	var env envelope
	if err := c.postJSON(ctx, path, payload, &env); err != nil {
		return err
	}
	// better-auth endpoints don't use envelope; handled elsewhere
	if env.Code != 0 {
		msg := env.Message
		if msg == "" {
			msg = "upstream error"
		}
		return &BizError{Code: env.Code, Message: msg}
	}
	if out == nil || len(env.Data) == 0 || string(env.Data) == "null" {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("decode data: %w", err)
	}
	return nil
}

func (c *Client) postJSON(ctx context.Context, path string, payload any, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", c.cfg.BaseURL)
	req.Header.Set("Referer", c.cfg.BaseURL+"/zh/ai-image-generator")

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return fmt.Errorf("%s status %d: %s", path, resp.StatusCode, truncate(string(raw), 300))
	}
	if out == nil {
		return nil
	}
	// allow empty
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s decode: %w (%s)", path, err, truncate(string(raw), 200))
	}
	// special-case: envelope path when out is *envelope already filled
	return nil
}

// BizError is a non-zero upstream code.
type BizError struct {
	Code    int
	Message string
}

func (e *BizError) Error() string {
	return fmt.Sprintf("upstream code=%d: %s", e.Code, e.Message)
}

// FetchBytes downloads a URL (for b64_json response).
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

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// EstimateCredits mirrors frontend formula for gpt-image-2.
func EstimateCredits(base, n int, quality, resolution string) int {
	if n < 1 {
		n = 1
	}
	if base <= 0 {
		base = 5
	}
	mult := 1
	if strings.EqualFold(quality, "high") {
		mult *= 2
	}
	if strings.EqualFold(resolution, "4K") {
		mult *= 2
	}
	return base * n * mult
}

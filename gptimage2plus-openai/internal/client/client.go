package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/gptimage2plus-openai/internal/config"
)

// Client talks to gptimage2.plus with NextAuth session cookie.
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
			// follow redirects for auth callbacks
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return fmt.Errorf("too many redirects")
				}
				return nil
			},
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

func (c *Client) sessionCookieName() string {
	name := strings.TrimSpace(c.cfg.SessionCookie)
	if name == "" {
		return "__Secure-next-auth.session-token"
	}
	return name
}

func (c *Client) injectSession(token string) error {
	u, err := url.Parse(c.cfg.BaseURL)
	if err != nil {
		return err
	}
	// NextAuth may use either secure or host-prefixed names depending on setup.
	names := []string{c.sessionCookieName(), "next-auth.session-token", "__Secure-next-auth.session-token"}
	seen := map[string]struct{}{}
	var cookies []*http.Cookie
	for _, name := range names {
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		cookies = append(cookies, &http.Cookie{
			Name:     name,
			Value:    token,
			Path:     "/",
			Secure:   true,
			HttpOnly: true,
		})
	}
	c.http.Jar.SetCookies(u, cookies)
	return nil
}

// EnsureAuth logs in via NextAuth credentials if needed.
func (c *Client) EnsureAuth(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.authed {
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
		// Anonymous trial may still work for text2img n=1 low/medium once/day.
		// Mark as "authed" so callers proceed; upstream will reject if needed.
		c.authed = true
		return nil
	}
	if err := c.signInCredentials(ctx, email, pass); err != nil {
		return err
	}
	if ok, _ := c.sessionOK(ctx); !ok {
		return fmt.Errorf("login succeeded but session empty; check credentials or cookie name")
	}
	c.authed = true
	return nil
}

func (c *Client) sessionOK(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.BaseURL+"/api/auth/session", nil)
	if err != nil {
		return false, err
	}
	c.setBrowserHeaders(req, "")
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
	if s == "" || s == "null" || s == "{}" {
		return false, nil
	}
	// Must contain a user object for a real session.
	var sess map[string]any
	if err := json.Unmarshal(body, &sess); err != nil {
		return false, nil
	}
	if _, ok := sess["user"]; ok {
		return true, nil
	}
	// Some NextAuth versions nest under session.user
	if session, ok := sess["session"].(map[string]any); ok {
		if _, ok := session["user"]; ok {
			return true, nil
		}
	}
	return len(sess) > 0, nil
}

type csrfResp struct {
	CSRFToken string `json:"csrfToken"`
}

func (c *Client) fetchCSRF(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.BaseURL+"/api/auth/csrf", nil)
	if err != nil {
		return "", err
	}
	c.setBrowserHeaders(req, "")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("csrf status %d: %s", resp.StatusCode, truncate(string(body), 200))
	}
	var out csrfResp
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("csrf decode: %w (%s)", err, truncate(string(body), 200))
	}
	if out.CSRFToken == "" {
		return "", fmt.Errorf("empty csrfToken")
	}
	return out.CSRFToken, nil
}

// signInCredentials uses NextAuth credentials provider.
// POST /api/auth/callback/credentials with form: csrfToken, email, password, json=true, redirect=false
func (c *Client) signInCredentials(ctx context.Context, email, password string) error {
	csrf, err := c.fetchCSRF(ctx)
	if err != nil {
		return fmt.Errorf("csrf: %w", err)
	}
	form := url.Values{}
	form.Set("csrfToken", csrf)
	form.Set("email", email)
	form.Set("password", password)
	form.Set("callbackUrl", c.cfg.BaseURL+"/")
	form.Set("json", "true")
	form.Set("redirect", "false")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/api/auth/callback/credentials", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	c.setBrowserHeaders(req, c.cfg.BaseURL+"/zh-CN/login")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	// Success shapes:
	// - JSON {url: "..."} or {ok:true}
	// - 200/302 with Set-Cookie session
	if resp.StatusCode >= 400 {
		return fmt.Errorf("credentials login status %d: %s", resp.StatusCode, truncate(string(body), 300))
	}
	low := strings.ToLower(string(body))
	if strings.Contains(low, "credentialssignin") || strings.Contains(low, `"error"`) {
		return fmt.Errorf("credentials login failed: %s", truncate(string(body), 300))
	}
	return nil
}

// GenerateRequest maps to POST /api/generate body (Zod schema).
type GenerateRequest struct {
	Prompt         string   `json:"prompt"`
	Type           string   `json:"type"` // text2img | edit
	Size           string   `json:"size"`
	Quality        string   `json:"quality"`
	N              int      `json:"n"`
	ToolSlug       string   `json:"toolSlug,omitempty"`
	InputImageKeys []string `json:"inputImageKeys,omitempty"`
	MaskKey        string   `json:"maskKey,omitempty"`
	Background     string   `json:"background,omitempty"`
}

// Generation is the create/poll response.
type Generation struct {
	ID           string          `json:"id"`
	GenerationID string          `json:"generationId"`
	Status       string          `json:"status"` // queued|running|uploading|succeeded|failed
	Outputs      []OutputItem    `json:"outputs"`
	Error        json.RawMessage `json:"error"`
	Message      string          `json:"message"`
	// catch-all fields from various error shapes
	Code string `json:"code"`
}

type OutputItem struct {
	PNG string `json:"png"`
	URL string `json:"url"`
	// some responses may nest differently
	Image string `json:"image"`
	Src   string `json:"src"`
}

func (g *Generation) TaskID() string {
	if g == nil {
		return ""
	}
	if g.ID != "" {
		return g.ID
	}
	return g.GenerationID
}

func (g *Generation) ImageURLs() []string {
	if g == nil {
		return nil
	}
	out := make([]string, 0, len(g.Outputs))
	for _, o := range g.Outputs {
		u := firstNonEmpty(o.PNG, o.URL, o.Image, o.Src)
		if u != "" {
			out = append(out, u)
		}
	}
	return out
}

func (g *Generation) ErrorText() string {
	if g == nil {
		return "unknown error"
	}
	if g.Message != "" {
		return g.Message
	}
	if len(g.Error) > 0 && string(g.Error) != "null" {
		// try string
		var s string
		if err := json.Unmarshal(g.Error, &s); err == nil && s != "" {
			return s
		}
		// try {message}
		var obj struct {
			Message string `json:"message"`
			Code    string `json:"code"`
			Error   string `json:"error"`
		}
		if err := json.Unmarshal(g.Error, &obj); err == nil {
			return firstNonEmpty(obj.Message, obj.Error, obj.Code, string(g.Error))
		}
		return string(g.Error)
	}
	return "generation " + g.Status
}

// UpstreamError is a typed upstream failure for HTTP mapping.
type UpstreamError struct {
	Status  int
	Message string
	Code    string
}

func (e *UpstreamError) Error() string {
	if e == nil {
		return "upstream error"
	}
	if e.Code != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return e.Message
}

// Generate creates a generation task.
func (c *Client) Generate(ctx context.Context, req GenerateRequest) (*Generation, error) {
	if err := c.EnsureAuth(ctx); err != nil {
		return nil, err
	}
	if req.N <= 0 {
		req.N = 1
	}
	var out Generation
	if err := c.postJSON(ctx, "/api/generate", req, &out); err != nil {
		return nil, err
	}
	// Some responses only put generationId
	if out.ID == "" && out.GenerationID != "" {
		out.ID = out.GenerationID
	}
	return &out, nil
}

// GetGeneration polls a single generation by id.
func (c *Client) GetGeneration(ctx context.Context, id string) (*Generation, error) {
	if err := c.EnsureAuth(ctx); err != nil {
		return nil, err
	}
	var out Generation
	if err := c.getJSON(ctx, "/api/generations/"+url.PathEscape(id), &out); err != nil {
		return nil, err
	}
	if out.ID == "" {
		out.ID = id
	}
	return &out, nil
}

// WaitGeneration polls until terminal status or timeout.
func (c *Client) WaitGeneration(ctx context.Context, id string) (*Generation, error) {
	deadline := time.Now().Add(c.cfg.PollTimeout)
	ticker := time.NewTicker(c.cfg.PollInterval)
	defer ticker.Stop()

	for {
		gen, err := c.GetGeneration(ctx, id)
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(gen.Status) {
		case "succeeded", "success", "completed", "failed", "error", "canceled", "cancelled":
			return gen, nil
		}
		if time.Now().After(deadline) {
			return gen, fmt.Errorf("poll timeout after %s (last status=%s)", c.cfg.PollTimeout, gen.Status)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// UploadResult is POST /api/upload response.
type UploadResult struct {
	URL string `json:"url"`
	Key string `json:"key"`
}

// UploadImage requests a presigned URL then PUTs the file bytes. Returns storage key.
func (c *Client) UploadImage(ctx context.Context, filename, contentType string, data []byte) (string, error) {
	if err := c.EnsureAuth(ctx); err != nil {
		return "", err
	}
	if contentType == "" {
		contentType = sniffContentType(filename, data)
	}
	if filename == "" {
		filename = "image.png"
	}
	meta := map[string]any{
		"filename":    filename,
		"contentType": contentType,
		"size":        len(data),
	}
	var up UploadResult
	if err := c.postJSON(ctx, "/api/upload", meta, &up); err != nil {
		return "", err
	}
	if up.URL == "" || up.Key == "" {
		return "", fmt.Errorf("upload meta incomplete: url=%q key=%q", up.URL, up.Key)
	}

	putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, up.URL, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	putReq.Header.Set("Content-Type", contentType)
	// Presigned R2/S3 URLs usually should NOT send Origin; keep minimal headers.
	putResp, err := c.http.Do(putReq)
	if err != nil {
		return "", fmt.Errorf("put upload: %w", err)
	}
	defer putResp.Body.Close()
	putBody, _ := io.ReadAll(io.LimitReader(putResp.Body, 1<<20))
	if putResp.StatusCode >= 400 {
		return "", fmt.Errorf("put upload status %d: %s", putResp.StatusCode, truncate(string(putBody), 300))
	}
	return up.Key, nil
}

// FetchBytes downloads a CDN URL (for b64_json response).
func (c *Client) FetchBytes(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/122.0.0.0 Safari/537.36")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, fmt.Errorf("download status %d: %s", resp.StatusCode, truncate(string(body), 200))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}

// Credits from GET /api/account/credits (shape may vary).
type Credits struct {
	Credits          int `json:"credits"`
	RemainingCredits int `json:"remainingCredits"`
	Balance          int `json:"balance"`
}

func (c *Client) GetCredits(ctx context.Context) (*Credits, error) {
	if err := c.EnsureAuth(ctx); err != nil {
		return nil, err
	}
	var out Credits
	if err := c.getJSON(ctx, "/api/account/credits", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) postJSON(ctx context.Context, apiPath string, payload any, out any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+apiPath, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	c.setBrowserHeaders(req, c.cfg.BaseURL+"/zh-CN/tools/text-to-image")
	req.Header.Set("Content-Type", "application/json")
	if apiPath == "/api/generate" {
		req.Header.Set("Idempotency-Key", newUUID())
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return parseHTTPError(resp.StatusCode, body)
	}
	if out == nil || len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode %s: %w (%s)", apiPath, err, truncate(string(body), 200))
	}
	return nil
}

func (c *Client) getJSON(ctx context.Context, apiPath string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.BaseURL+apiPath, nil)
	if err != nil {
		return err
	}
	c.setBrowserHeaders(req, c.cfg.BaseURL+"/zh-CN/tools/text-to-image")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return parseHTTPError(resp.StatusCode, body)
	}
	if out == nil || len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode %s: %w (%s)", apiPath, err, truncate(string(body), 200))
	}
	return nil
}

func (c *Client) setBrowserHeaders(req *http.Request, referer string) {
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/122.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	// Origin is required by plus API (403 Missing Origin without it).
	req.Header.Set("Origin", c.cfg.BaseURL)
	if referer != "" {
		req.Header.Set("Referer", referer)
	} else {
		req.Header.Set("Referer", c.cfg.BaseURL+"/")
	}
}

func parseHTTPError(status int, body []byte) error {
	msg := strings.TrimSpace(string(body))
	code := ""
	// try JSON
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err == nil {
		if v, ok := obj["message"].(string); ok && v != "" {
			msg = v
		} else if v, ok := obj["error"].(string); ok && v != "" {
			msg = v
		} else if errObj, ok := obj["error"].(map[string]any); ok {
			if v, ok := errObj["message"].(string); ok && v != "" {
				msg = v
			}
			if v, ok := errObj["code"].(string); ok {
				code = v
			}
		}
		if v, ok := obj["code"].(string); ok {
			code = v
		}
	}
	if msg == "" {
		msg = fmt.Sprintf("upstream status %d", status)
	}
	return &UpstreamError{Status: status, Message: msg, Code: code}
}

func sniffContentType(filename string, data []byte) string {
	ext := strings.ToLower(path.Ext(filename))
	switch ext {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	}
	if len(data) > 0 {
		return http.DetectContentType(data)
	}
	return "image/png"
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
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

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// extremely unlikely; fall back to timestamp-ish hex
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	// RFC 4122 version 4
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

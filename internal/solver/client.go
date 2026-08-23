package solver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/observability"
)

const (
	DefaultURL       = "http://127.0.0.1:5072"
	HealthTimeout    = 5 * time.Second
	SubmitTimeout    = 10 * time.Second
	PollTimeout      = 5 * time.Second
	PollInterval     = 2 * time.Second
	MaxPolls         = 30
	TestSolveTimeout = 45 * time.Second
	DemoPageURL      = "https://turnstile.zeroclover.io/"
	DemoSiteKey      = "0x4AAAAAAAyPVWFXuP-NPeMP"
)

var unsolvablePatterns = []string{
	"CAPTCHA_UNSOLVABLE",
	"UNSOLVABLE",
	"CAPTCHA_FAIL",
	"WORKERS COULD NOT SOLVE",
}

type HealthStats struct {
	SuccessRate float64 `json:"success_rate"`
	Total       int     `json:"total"`
	Successes   int     `json:"successes"`
	Failures    int     `json:"failures"`
}

type HealthResult struct {
	URL    string      `json:"url"`
	OK     bool        `json:"ok"`
	Status string      `json:"status"`
	Stats  HealthStats `json:"stats"`
}

type TestResult struct {
	OK        bool   `json:"ok"`
	ElapsedMS int    `json:"elapsed_ms"`
	TokenLen  int    `json:"token_len"`
	Error     string `json:"error,omitempty"`
}

type Client struct {
	HTTP         *http.Client
	Timeout      time.Duration
	PollInterval time.Duration
	MaxPolls     int
}

func NewClient(httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &Client{
		HTTP:         httpClient,
		Timeout:      15 * time.Second,
		PollInterval: PollInterval,
		MaxPolls:     MaxPolls,
	}
}

func NormalizeURLs(value any) []string {
	var raw []string
	switch typed := value.(type) {
	case string:
		raw = strings.Split(typed, ",")
	case []string:
		raw = typed
	case []any:
		for _, item := range typed {
			raw = append(raw, fmt.Sprint(item))
		}
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		url := strings.TrimRight(strings.TrimSpace(item), "/")
		if url != "" {
			out = append(out, url)
		}
	}
	return out
}

// ValidateBaseURL 只允许 http/https。Solver 默认部署在本机/compose 内网，
// 这里至少拒绝 file://、ftp:// 等非 HTTP scheme，避免客户端被配置成读本地文件。
func ValidateBaseURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("solver url 为空")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("solver url 无效: %w", err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("solver url 仅允许 http/https，拒绝 %s", scheme)
	}
	if parsed.Host == "" {
		return fmt.Errorf("solver url 缺少 host")
	}
	return nil
}

func (c *Client) Health(ctx context.Context, baseURL string) HealthResult {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	result := HealthResult{URL: baseURL, Status: "unknown"}
	if err := ValidateBaseURL(baseURL); err != nil {
		result.Status = "unreachable"
		return result
	}
	payload, status, err := c.getJSON(ctx, baseURL+"/health", HealthTimeout)
	if err != nil {
		result.Status = "unreachable"
		return result
	}
	if status < 200 || status >= 300 {
		result.Status = fmt.Sprintf("http_%d", status)
		return result
	}
	if payload != nil {
		result.Status = strings.TrimSpace(fmt.Sprint(payload["status"]))
	}
	result.OK = result.Status == "ok"
	statsPayload, _, statsErr := c.getJSON(ctx, baseURL+"/health/stats", HealthTimeout)
	if statsErr == nil && statsPayload != nil {
		result.Stats = HealthStats{
			SuccessRate: asFloat(statsPayload["success_rate"]),
			Total:       asInt(statsPayload["total"]),
			Successes:   asInt(statsPayload["successes"]),
			Failures:    asInt(statsPayload["failures"]),
		}
	}
	return result
}

func (c *Client) CheckAll(ctx context.Context, urls []string) []HealthResult {
	normalized := NormalizeURLs(urls)
	if len(normalized) == 0 {
		normalized = []string{DefaultURL}
	}
	out := make([]HealthResult, 0, len(normalized))
	for _, item := range normalized {
		out = append(out, c.Health(ctx, item))
	}
	return out
}

func (c *Client) Submit(ctx context.Context, baseURL, pageURL, siteKey, action, proxy string) (string, bool, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if err := ValidateBaseURL(baseURL); err != nil {
		return "", false, err
	}
	query := url.Values{}
	query.Set("url", pageURL)
	query.Set("sitekey", siteKey)
	if strings.TrimSpace(action) != "" {
		query.Set("action", action)
	}
	if strings.TrimSpace(proxy) != "" {
		query.Set("proxy", proxy)
	}
	payload, _, err := c.getJSON(ctx, baseURL+"/turnstile?"+query.Encode(), SubmitTimeout)
	if err != nil {
		return "", false, fmt.Errorf("solver 提交失败（%s）: %w", baseURL, err)
	}
	if payload == nil {
		return "", false, fmt.Errorf("solver 返回非对象响应")
	}
	if asInt(payload["errorId"]) != 0 {
		desc := firstNonEmpty(asString(payload["errorDescription"]), asString(payload["errorCode"]), "unknown")
		return "", false, fmt.Errorf("solver 提交返回 errorId=%v: %s", payload["errorId"], desc)
	}
	if token := extractToken(payload); token != "" {
		return token, true, nil
	}
	taskID := firstNonEmpty(asString(payload["taskId"]), asString(payload["task_id"]))
	if taskID == "" {
		return "", false, fmt.Errorf("solver 响应既无 taskId 也无 token")
	}
	return taskID, false, nil
}

func (c *Client) PollResult(ctx context.Context, baseURL, taskID string) (string, bool, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if err := ValidateBaseURL(baseURL); err != nil {
		return "", false, err
	}
	rawURL := baseURL + "/result?id=" + url.QueryEscape(taskID)
	payload, _, err := c.getJSON(ctx, rawURL, PollTimeout)
	if err != nil {
		if isContextError(err) {
			return "", false, err
		}
		return "", false, nil
	}
	if payload == nil {
		return "", false, nil
	}
	if asInt(payload["errorId"]) != 0 {
		desc := firstNonEmpty(asString(payload["errorDescription"]), asString(payload["errorCode"]))
		if strings.Contains(strings.ToLower(desc), "not found") {
			return "", false, nil
		}
		if isUnsolvable(desc) {
			return "", false, fmt.Errorf("%s", firstNonEmpty(desc, "solver 判定 CAPTCHA_FAIL"))
		}
		return "", false, fmt.Errorf("solver 轮询错误 errorId=%v: %s", payload["errorId"], desc)
	}
	status := strings.ToUpper(asString(payload["status"]))
	if status == "PROCESSING" {
		return "", false, nil
	}
	if status == "CAPTCHA_FAIL" {
		return "", false, fmt.Errorf("CAPTCHA_FAIL")
	}
	if token := extractToken(payload); token != "" {
		return token, true, nil
	}
	return "", false, nil
}

func (c *Client) Solve(ctx context.Context, baseURL, pageURL, siteKey, action, proxy string) (string, error) {
	taskOrToken, direct, err := c.Submit(ctx, baseURL, pageURL, siteKey, action, proxy)
	if err != nil {
		return "", err
	}
	if direct {
		return taskOrToken, nil
	}
	interval := c.PollInterval
	if interval <= 0 {
		interval = PollInterval
	}
	maxPolls := c.MaxPolls
	if maxPolls <= 0 {
		maxPolls = MaxPolls
	}
	if err := wait(ctx, interval); err != nil {
		return "", fmt.Errorf("solver %s 求解超过墙钟预算: %w", baseURL, err)
	}
	for i := 0; i < maxPolls; i++ {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("solver %s 求解超过墙钟预算: %w", baseURL, err)
		}
		token, ready, err := c.PollResult(ctx, baseURL, taskOrToken)
		if err != nil {
			if isContextError(err) {
				return "", fmt.Errorf("solver %s 求解超过墙钟预算: %w", baseURL, err)
			}
			return "", err
		}
		if ready {
			return token, nil
		}
		if err := wait(ctx, interval); err != nil {
			return "", fmt.Errorf("solver %s 求解超过墙钟预算: %w", baseURL, err)
		}
	}
	return "", fmt.Errorf("solver %s 求解超时（%d 次轮询）", baseURL, maxPolls)
}

func (c *Client) TestSolve(ctx context.Context, urls []string) TestResult {
	started := time.Now()
	normalized := NormalizeURLs(urls)
	if len(normalized) == 0 {
		normalized = []string{DefaultURL}
	}
	baseURL := normalized[0]
	if err := ValidateBaseURL(baseURL); err != nil {
		return TestResult{
			OK:        false,
			ElapsedMS: int(time.Since(started).Milliseconds()),
			Error:     observability.RedactAuth(err.Error(), 1000),
		}
	}
	solveCtx, cancel := withDeadlineCap(ctx, TestSolveTimeout)
	defer cancel()
	token, err := c.Solve(solveCtx, baseURL, DemoPageURL, DemoSiteKey, "", "")
	if err != nil {
		return TestResult{
			OK:        false,
			ElapsedMS: int(time.Since(started).Milliseconds()),
			Error:     observability.RedactAuth(err.Error(), 1000),
		}
	}
	return TestResult{
		OK:        true,
		ElapsedMS: int(time.Since(started).Milliseconds()),
		TokenLen:  len(token),
	}
}

func (c *Client) getJSON(ctx context.Context, rawURL string, timeout time.Duration) (map[string]any, int, error) {
	if c == nil || c.HTTP == nil {
		return nil, 0, fmt.Errorf("solver client is not initialized")
	}
	reqCtx := ctx
	cancel := func() {}
	if timeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, preferContextError(ctx, err)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, 0, preferContextError(ctx, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, preferContextError(ctx, err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return map[string]any{}, resp.StatusCode, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, resp.StatusCode, err
	}
	return payload, resp.StatusCode, nil
}

func withDeadlineCap(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		return ctx, func() {}
	}
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 && remaining <= limit {
			return ctx, func() {}
		}
	}
	return context.WithTimeout(ctx, limit)
}

func wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func preferContextError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if isContextError(err) {
		return err
	}
	return err
}

func isUnsolvable(err any) bool {
	text := strings.ToUpper(fmt.Sprint(err))
	for _, pattern := range unsolvablePatterns {
		if strings.Contains(text, pattern) {
			return true
		}
	}
	return false
}

func extractToken(payload map[string]any) string {
	if token := asString(payload["token"]); token != "" {
		return token
	}
	if solution, ok := payload["solution"].(map[string]any); ok {
		if token := firstNonEmpty(asString(solution["token"]), asString(solution["value"])); token != "" {
			return token
		}
	}
	return asString(payload["value"])
}

func asString(value any) string {
	if value == nil {
		return ""
	}
	text := strings.TrimSpace(fmt.Sprint(value))
	if text == "<nil>" {
		return ""
	}
	return text
}

func asInt(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case json.Number:
		n, _ := typed.Int64()
		return int(n)
	default:
		return 0
	}
}

func asFloat(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case json.Number:
		n, _ := typed.Float64()
		return n
	default:
		return 0
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func IsTimeout(err error) bool {
	return err != nil && (isContextError(err) || strings.Contains(err.Error(), "墙钟预算") || strings.Contains(err.Error(), "求解超时"))
}

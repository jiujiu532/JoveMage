package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/transport"
)

// Requirements 是 sentinel/chat-requirements 的 typed 投影。
type Requirements struct {
	Token          string
	ProofToken     string
	TurnstileToken string
	SOToken        string
	PrepareToken   string
}

type RequirementsPort interface {
	Resolve(ctx context.Context, account map[string]any, fp Fingerprint) (Requirements, error)
}

// SolverPort 是外部 Turnstile solver 的边界。真实 Camoufox/Patchright 不在本插件内。
type SolverPort interface {
	Solve(ctx context.Context, dx, sourceP string) (string, error)
}

var (
	ErrRequirementsUnimplemented = errors.New("chatgpt requirements solver is not implemented in this slice")
	ErrArkoseRequired            = errors.New("chat requirements requires arkose token, which is not implemented")
	// ErrTurnstileUnavailable 表示 prepare 返回 turnstile.required 但没有配置 solver。
	ErrTurnstileUnavailable = errors.New("chat requirements requires turnstile token, but no solver is configured")
	// ErrMissingRequirementsToken 表示 finalize 响应缺少 `token`。
	ErrMissingRequirementsToken = errors.New("missing chat requirements token")
)

type StaticRequirements struct {
	Value Requirements
}

func (s StaticRequirements) Resolve(context.Context, map[string]any, Fingerprint) (Requirements, error) {
	return s.Value, nil
}

type UnimplementedRequirements struct{}

func (UnimplementedRequirements) Resolve(context.Context, map[string]any, Fingerprint) (Requirements, error) {
	return Requirements{}, ErrRequirementsUnimplemented
}

func ConversationHeaders(requirements Requirements, extra map[string]string) map[string]string {
	headers := map[string]string{
		"Accept":       "text/event-stream",
		"Content-Type": "application/json",
	}
	if token := strings.TrimSpace(requirements.Token); token != "" {
		headers["OpenAI-Sentinel-Chat-Requirements-Token"] = token
	}
	if token := strings.TrimSpace(requirements.ProofToken); token != "" {
		headers["OpenAI-Sentinel-Proof-Token"] = token
	}
	if token := strings.TrimSpace(requirements.TurnstileToken); token != "" {
		headers["OpenAI-Sentinel-Turnstile-Token"] = token
	}
	if token := strings.TrimSpace(requirements.SOToken); token != "" {
		headers["OpenAI-Sentinel-SO-Token"] = token
	}
	for key, value := range extra {
		headers[key] = value
	}
	return headers
}

// RequirementsClient 是 requirements/sentinel/PoW/Turnstile 边界的本地可测实现。
//
// 它复刻 Python `services/openai_backend_api.py::_get_chat_requirements` 的
// prepare →（PoW/Turnstile）→ finalize 两步流程：请求 `/backend-api/sentinel/
// chat-requirements/{prepare,finalize}`（匿名账号走 `/backend-anon`），把最终
// `token` 与 proof/turnstile/SO token 组装成 `Requirements`，供 ConversationHeaders
// 注入对话请求。真实浏览器 PoW 指纹与 Turnstile solver 分别由 PoWPort/SolverPort
// 抽象；本 slice 只提供本地 fixture 闭环所需的 SHA3-512 参考 PoW 与测试 solver。
type RequirementsClient struct {
	Transport transport.Transport
	// BaseURL 默认取 BaseURL（https://chatgpt.com），测试可改写为 fixture。
	BaseURL string
	// UserAgent 为空时回退到 Fingerprint.UserAgent / DefaultUserAgent。
	UserAgent string
	Solver    SolverPort
	PoW       PoWPort
	Timeout   time.Duration
}

// NewRequirementsClient 构造一个使用给定传输层的 requirements 客户端。
// solver 可空：只有当 prepare 返回 turnstile.required 时才需要。
func NewRequirementsClient(transportLayer transport.Transport, solver SolverPort) *RequirementsClient {
	return &RequirementsClient{Transport: transportLayer, Solver: solver}
}

func (c RequirementsClient) Resolve(ctx context.Context, account map[string]any, fp Fingerprint) (Requirements, error) {
	if c.Transport == nil {
		return Requirements{}, ErrRequirementsUnimplemented
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Requirements{}, err
	}
	base := RequirementsPath
	if accessTokenOf(account) == "" {
		base = AnonRequirementsPath
	}
	ua := firstNonEmpty(fp.UserAgent, c.UserAgent, DefaultUserAgent)
	pToken := BuildLegacyRequirementsToken(ua, nil, "")

	prepareData, err := c.prepare(ctx, base, pToken, account, fp, ua)
	if err != nil {
		return Requirements{}, err
	}
	if prepareData.arkoseRequired() {
		return Requirements{}, ErrArkoseRequired
	}

	proofToken := ""
	if pw, ok := prepareData.proofOfWork(); ok {
		poW := c.PoW
		if poW == nil {
			poW = SHA3PoWSolver{}
		}
		proofToken, err = poW.SolveProof(ctx, pw.seed, pw.difficulty, ua)
		if err != nil {
			if ctx.Err() != nil {
				return Requirements{}, ctx.Err()
			}
			return Requirements{}, RequirementsError("failed to solve proof token: " + err.Error())
		}
	}

	turnstileToken := ""
	if ts, ok := prepareData.turnstile(); ok && ts.dx != "" {
		if c.Solver == nil {
			return Requirements{}, ErrTurnstileUnavailable
		}
		turnstileToken, err = c.Solver.Solve(ctx, ts.dx, pToken)
		if err != nil {
			if ctx.Err() != nil {
				return Requirements{}, ctx.Err()
			}
			return Requirements{}, RequirementsError("turnstile solve failed: " + err.Error())
		}
	}

	finalizeData, err := c.finalize(ctx, base, prepareData.prepareToken(), proofToken, turnstileToken, account, fp, ua)
	if err != nil {
		return Requirements{}, err
	}
	token := finalizeData.token()
	if token == "" {
		return Requirements{}, ErrMissingRequirementsToken
	}
	return Requirements{
		Token:          token,
		ProofToken:     proofToken,
		TurnstileToken: turnstileToken,
		SOToken:        finalizeData.soToken(),
		PrepareToken:   prepareData.prepareToken(),
	}, nil
}

// -- prepare / finalize ------------------------------------------------------

func (c RequirementsClient) prepare(ctx context.Context, base, pToken string, account map[string]any, fp Fingerprint, ua string) (requirementsData, error) {
	body, _ := json.Marshal(map[string]any{"p": pToken})
	resp, err := c.post(ctx, c.requirementsURL(base, "/prepare"), body, account, fp, ua)
	if err != nil {
		return requirementsData{}, c.classify(err, "chat_requirements_prepare")
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return requirementsData{}, ClassifyHTTP(resp.Status, resp.Headers, resp.Text(), "chat_requirements_prepare")
	}
	data, err := parseRequirementsData(resp.Body)
	if err != nil {
		return requirementsData{}, RequirementsError("invalid prepare response: " + err.Error())
	}
	return data, nil
}

func (c RequirementsClient) finalize(ctx context.Context, base, prepareToken, proofToken, turnstileToken string, account map[string]any, fp Fingerprint, ua string) (requirementsData, error) {
	body, _ := json.Marshal(map[string]any{
		"prepare_token":   prepareToken,
		"proof_token":     proofToken,
		"turnstile_token": turnstileToken,
	})
	resp, err := c.post(ctx, c.requirementsURL(base, "/finalize"), body, account, fp, ua)
	if err != nil {
		return requirementsData{}, c.classify(err, "chat_requirements_finalize")
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return requirementsData{}, ClassifyHTTP(resp.Status, resp.Headers, resp.Text(), "chat_requirements_finalize")
	}
	data, err := parseRequirementsData(resp.Body)
	if err != nil {
		return requirementsData{}, RequirementsError("invalid finalize response: " + err.Error())
	}
	return data, nil
}

func (c RequirementsClient) post(ctx context.Context, url string, body []byte, account map[string]any, fp Fingerprint, ua string) (transport.Response, error) {
	base := c.baseURL()
	headers := map[string]string{
		"Content-Type": "application/json",
		"User-Agent":   ua,
		"Origin":       base,
		"Referer":      base + "/",
	}
	token := accessTokenOf(account)
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	if wsID := ExtractWorkspaceAccountID(account, token); wsID != "" {
		headers["ChatGPT-Account-ID"] = wsID
	}
	if fp.DeviceID != "" {
		headers["OAI-Device-Id"] = fp.DeviceID
	}
	if fp.SessionID != "" {
		headers["OAI-Session-Id"] = fp.SessionID
	}
	proxyURL, requireProxy := resolveAccountEgress(account)
	return c.Transport.Do(ctx, transport.Request{
		Method:        http.MethodPost,
		URL:           url,
		Headers:       headers,
		Body:          body,
		Proxy:         proxyURL,
		RequireProxy:  requireProxy,
		SkipSSLVerify: asBool(account["skip_ssl_verify"]),
		Timeout:       c.timeout(),
	})
}

func (c RequirementsClient) requirementsURL(base, suffix string) string {
	return strings.TrimRight(c.baseURL(), "/") + base + suffix
}

func (c RequirementsClient) baseURL() string {
	if strings.TrimSpace(c.BaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	}
	return BaseURL
}

func (c RequirementsClient) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return time.Duration(DefaultRequirementsTimeoutSeconds) * time.Second
}

// classify 把传输层错误映射为 ChatGPT 类型化错误，兼容迁移期 bridge 的上游
// HTTP 状态（transport.StatusError）。
func (c RequirementsClient) classify(err error, contextLabel string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, transport.ErrProxyRequired) || errors.Is(err, transport.ErrProxyUnavailable) {
		return err
	}
	if statusErr := asStatusError(err); statusErr != nil {
		return ClassifyHTTP(statusErr.StatusCode(), nil, statusErr.Message, contextLabel)
	}
	return TemporaryError(contextLabel+": "+err.Error(), 0)
}

// -- response parsing --------------------------------------------------------

// requirementsData 是 prepare/finalize JSON 响应的最小投影。
type requirementsData struct {
	raw map[string]any
}

func parseRequirementsData(body []byte) (requirementsData, error) {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return requirementsData{}, err
	}
	if raw == nil {
		return requirementsData{}, errors.New("empty requirements response")
	}
	return requirementsData{raw: raw}, nil
}

func (d requirementsData) prepareToken() string {
	return asString(d.raw["prepare_token"])
}

func (d requirementsData) token() string {
	return asString(d.raw["token"])
}

func (d requirementsData) soToken() string {
	return asString(d.raw["so_token"])
}

func (d requirementsData) arkoseRequired() bool {
	arkose, _ := d.raw["arkose"].(map[string]any)
	return asBool(arkose["required"])
}

type proofOfWorkInfo struct {
	required   bool
	seed       string
	difficulty string
}

func (d requirementsData) proofOfWork() (proofOfWorkInfo, bool) {
	pw, ok := d.raw["proofofwork"].(map[string]any)
	if !ok {
		return proofOfWorkInfo{}, false
	}
	info := proofOfWorkInfo{
		required:   asBool(pw["required"]),
		seed:       asString(pw["seed"]),
		difficulty: asString(pw["difficulty"]),
	}
	return info, info.required && info.seed != "" && info.difficulty != ""
}

type turnstileInfo struct {
	required bool
	dx       string
}

func (d requirementsData) turnstile() (turnstileInfo, bool) {
	ts, ok := d.raw["turnstile"].(map[string]any)
	if !ok {
		return turnstileInfo{}, false
	}
	info := turnstileInfo{
		required: asBool(ts["required"]),
		dx:       asString(ts["dx"]),
	}
	return info, info.required
}

func accessTokenOf(account map[string]any) string {
	if account == nil {
		return ""
	}
	return firstNonEmpty(asString(account["access_token"]), asString(account["token"]))
}

// RequirementsError 包装 requirements 流程中的可预期失败（保留 redact 语义）。
func RequirementsError(message string) error {
	return NewError(KindTemporary, http.StatusServiceUnavailable, message)
}

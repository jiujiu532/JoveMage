package accounts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/observability"
)

// ErrTerminalCredential 表示上游明确判定该账号凭据已不可恢复失效（如 invalid_grant / 401 吊销）。
// 仅命中此类不可恢复错误时才将账号状态标为「异常」提示人工更新，临时故障绝不伤号。
var ErrTerminalCredential = errors.New("account credential permanently invalidated")

// RefreshOutcome 表示单次已有账号授权续期的分类结论。
type RefreshOutcome string

const (
	RefreshOutcomeUpdated        RefreshOutcome = "updated"
	RefreshOutcomeSkipped        RefreshOutcome = "skipped"
	RefreshOutcomeConflict       RefreshOutcome = "conflict"
	RefreshOutcomeTemporaryError RefreshOutcome = "temporary_error"
	RefreshOutcomeInvalidated    RefreshOutcome = "invalidated"
)

// SingleRefreshResult 是单账号授权续期的脱敏结果投影。
type SingleRefreshResult struct {
	AccountID  string         `json:"account_id"`
	Outcome    RefreshOutcome `json:"outcome"`
	Shared     bool           `json:"shared,omitempty"`
	Generation uint64         `json:"generation,omitempty"`
	Reason     string         `json:"reason,omitempty"`
}

// RefreshApply 是锁外完成上游续期后向持久化层提交的乐观 CAS 更新载荷。
type RefreshApply struct {
	Identity             string
	ExpectedCredDigest   string
	Kind                 RefreshOutcome
	NewAccessToken       string
	NewRefreshToken      string
	NewSessionToken      string
	NewIDToken           string
	NewAccountID         string
	NewQuota             *int
	NewImageQuotaUnknown *bool
	DiagnosticError      string
}

// RefreshCommitResult 是持久化层执行乐观 CAS 写回后的结果。
type RefreshCommitResult struct {
	CommitMeta
	Updated         bool
	Conflict        bool
	SkippedDisabled bool
	Reason          string
}

// AccountRefreshStore 是续期结果持久化端口；*AccountsRepository 实现该接口。
type AccountRefreshStore interface {
	Generation() uint64
	ApplyRefreshResult(ctx context.Context, apply RefreshApply, now time.Time) (RefreshCommitResult, error)
}

type refreshFlight struct {
	done       chan struct{}
	waiters    int // 统一由 TokenRefresher.mu 互斥保护
	flightCtx  context.Context
	cancelFunc context.CancelFunc

	result SingleRefreshResult
	err    error
}

// TokenRefresher 协调已有上游账号的并发授权续期（R1 / R5 / AC4）：
//   - 纯维护已有账号，绝不触发任何注册或自动补号；
//   - 按稳定账号 Identity 单飞（singleflight）合并并发续期请求，同一时刻同一账号仅发 1 次上游请求；
//   - 已禁用（status=="禁用"/disabled 或 enabled==false）的账号直接跳过，不出站；
//   - 网络请求在写锁外执行；写回前核对当前状态与起始凭据指纹（CAS），防止旧请求覆盖新导入凭据；
//   - 临时网络故障、超时或 5xx 绝不删除健康账号，也不将其改为禁用或异常；仅明确吊销/invalid_grant 标为异常。
type TokenRefresher struct {
	Pool         *Pool
	Durable      AccountRefreshStore
	RefresherFor func(AccountSnapshot) (channels.CredentialRefresher, bool)
	Now          func() time.Time

	mu       sync.Mutex
	inflight map[string]*refreshFlight
}

// NewTokenRefresher 创建已有账号单飞续期协调器。
func NewTokenRefresher(pool *Pool, durable AccountRefreshStore, resolver func(AccountSnapshot) (channels.CredentialRefresher, bool)) *TokenRefresher {
	return &TokenRefresher{
		Pool:         pool,
		Durable:      durable,
		RefresherFor: resolver,
		inflight:     make(map[string]*refreshFlight),
	}
}

func (r *TokenRefresher) clockNow() time.Time {
	if r != nil && r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

// AccountCredentialDigest 计算账号当前全部凭据字段的确定性 SHA-256 指纹（不含明文），
// 用于锁外续期返回后的乐观并发校验（CAS）。
func AccountCredentialDigest(account AccountSnapshot) string {
	h := sha256.New()
	_, _ = h.Write([]byte("access:"))
	_, _ = h.Write([]byte(strings.TrimSpace(account.AccessToken)))
	_, _ = h.Write([]byte("\nrefresh:"))
	if account.Fields != nil {
		_, _ = h.Write([]byte(strings.TrimSpace(asString(account.Fields["refresh_token"]))))
	}
	_, _ = h.Write([]byte("\nsession:"))
	_, _ = h.Write([]byte(rawSessionToken(account.Fields)))
	_, _ = h.Write([]byte("\ncookie:"))
	_, _ = h.Write([]byte(canonicalCookie(rawCookie(account.Fields))))
	sum := h.Sum(nil)
	return hex.EncodeToString(sum)
}

// AccountProbeCredentialFingerprint 计算探活开始前的账号凭据与更新时间戳快照指纹（不含明文），
// 涵盖 access_token / refresh_token / session_token / cookie 以及 updated_at / last_refresh_at，
// 用于探活写回时在写锁内比对当前账号是否已被更新，防止陈旧探活覆盖新凭据状态与额度。
func AccountProbeCredentialFingerprint(account AccountSnapshot) string {
	h := sha256.New()
	_, _ = h.Write([]byte("cred:"))
	_, _ = h.Write([]byte(AccountCredentialDigest(account)))
	if account.Fields != nil {
		_, _ = h.Write([]byte("\nupdated_at:"))
		_, _ = h.Write([]byte(strings.TrimSpace(asString(account.Fields["updated_at"]))))
		_, _ = h.Write([]byte("\nlast_refresh_at:"))
		_, _ = h.Write([]byte(strings.TrimSpace(asString(account.Fields["last_refresh_at"]))))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// RefreshAccount 按稳定账号 Identity（或原始 token）执行单飞授权续期。
func (r *TokenRefresher) RefreshAccount(ctx context.Context, idOrToken string) (SingleRefreshResult, error) {
	return r.refreshAccount(ctx, idOrToken, false)
}

// RefreshAccountByStrictID 仅按稳定不透明 account_id 执行单飞授权续期，绝不回落匹配明文 access_token/session_token。
func (r *TokenRefresher) RefreshAccountByStrictID(ctx context.Context, accountID string) (SingleRefreshResult, error) {
	return r.refreshAccount(ctx, accountID, true)
}

func (r *TokenRefresher) refreshAccount(ctx context.Context, idOrToken string, strictID bool) (SingleRefreshResult, error) {
	if r == nil || r.Pool == nil {
		return SingleRefreshResult{}, errors.New("accounts: TokenRefresher requires a non-nil Pool")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return SingleRefreshResult{}, err
	}

	key := strings.TrimSpace(idOrToken)
	if key == "" {
		return SingleRefreshResult{}, &ValidationError{Message: "account identifier is required"}
	}

	var (
		account AccountSnapshot
		ok      bool
	)
	if strictID {
		account, ok = r.Pool.GetAccountByStrictID(key)
	} else {
		account, ok = r.Pool.GetAccount(key)
	}
	if !ok {
		return SingleRefreshResult{}, &NotFoundError{Message: "account not found"}
	}
	identity := account.Identity()
	if identity == "" {
		return SingleRefreshResult{}, &NotFoundError{Message: "account not found"}
	}

	// 已禁用账号直接跳过续期，绝不发起任何上游网络请求。
	if IsDisabledAccount(account) {
		return SingleRefreshResult{
			AccountID:  identity,
			Outcome:    RefreshOutcomeSkipped,
			Generation: r.currentGeneration(),
			Reason:     "account is disabled",
		}, nil
	}

	r.mu.Lock()
	if r.inflight == nil {
		r.inflight = make(map[string]*refreshFlight)
	}
	flight, joined := r.inflight[identity]
	if !joined {
		fCtx, fCancel := context.WithCancel(context.Background())
		flight = &refreshFlight{
			done:       make(chan struct{}),
			waiters:    1,
			flightCtx:  fCtx,
			cancelFunc: fCancel,
		}
		r.inflight[identity] = flight
		r.mu.Unlock()

		go func() {
			defer func() {
				r.mu.Lock()
				if r.inflight[identity] == flight {
					delete(r.inflight, identity)
				}
				r.mu.Unlock()
				flight.cancelFunc()
				close(flight.done)
			}()
			flight.result, flight.err = r.executeSingleFlight(flight.flightCtx, account)
		}()
	} else {
		flight.waiters++
		r.mu.Unlock()
	}

	select {
	case <-flight.done:
		res := flight.result
		if joined {
			res.Shared = true
		}
		return res, flight.err
	case <-ctx.Done():
		r.mu.Lock()
		flight.waiters--
		shouldCancel := flight.waiters <= 0
		if shouldCancel && r.inflight[identity] == flight {
			delete(r.inflight, identity)
		}
		r.mu.Unlock()
		if shouldCancel {
			flight.cancelFunc()
		}
		return SingleRefreshResult{}, ctx.Err()
	}
}

// RefreshBatch 顺序对给定账号列表（为空时取当前池中所有非禁用账号）执行已有账号续期维护。
// 绝不注册新账号或自动补号。
func (r *TokenRefresher) RefreshBatch(ctx context.Context, accountIDs []string) ([]SingleRefreshResult, error) {
	return r.refreshBatch(ctx, accountIDs, false)
}

// RefreshBatchByStrictID 严格按稳定不透明 account_ids 列表顺序执行已有账号续期维护，绝不回落匹配明文凭据。
func (r *TokenRefresher) RefreshBatchByStrictID(ctx context.Context, accountIDs []string) ([]SingleRefreshResult, error) {
	return r.refreshBatch(ctx, accountIDs, true)
}

func (r *TokenRefresher) refreshBatch(ctx context.Context, accountIDs []string, strictID bool) ([]SingleRefreshResult, error) {
	if r == nil || r.Pool == nil {
		return nil, errors.New("accounts: TokenRefresher requires a non-nil Pool")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	targets := make([]string, 0, len(accountIDs))
	if len(accountIDs) > 0 {
		targets = uniqueTokens(accountIDs)
	} else {
		for _, snap := range r.Pool.AllSnapshots() {
			if id := snap.Identity(); id != "" && !IsDisabledAccount(snap) {
				targets = append(targets, id)
			}
		}
	}

	results := make([]SingleRefreshResult, 0, len(targets))
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		res, err := r.refreshAccount(ctx, target, strictID)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return results, err
			}
			var notFound *NotFoundError
			if errors.As(err, &notFound) {
				continue
			}
			return results, err
		}
		results = append(results, res)
	}
	return results, nil
}

func (r *TokenRefresher) executeSingleFlight(ctx context.Context, startAccount AccountSnapshot) (SingleRefreshResult, error) {
	identity := startAccount.Identity()
	if IsDisabledAccount(startAccount) {
		return SingleRefreshResult{
			AccountID:  identity,
			Outcome:    RefreshOutcomeSkipped,
			Generation: r.currentGeneration(),
			Reason:     "account is disabled",
		}, nil
	}
	if r.RefresherFor == nil {
		return SingleRefreshResult{
			AccountID:  identity,
			Outcome:    RefreshOutcomeSkipped,
			Generation: r.currentGeneration(),
			Reason:     "no credential refresher configured",
		}, nil
	}
	refresher, ok := r.RefresherFor(startAccount)
	if !ok || refresher == nil {
		return SingleRefreshResult{
			AccountID:  identity,
			Outcome:    RefreshOutcomeSkipped,
			Generation: r.currentGeneration(),
			Reason:     "channel does not require token refresh",
		}, nil
	}

	// ChatGPT 账号缺少 refresh_token 时无法发起 OAuth 刷新，直接跳过并计入 skipped，绝不假报 updated=1。
	channelID := ChannelIDOf(startAccount.SourceType, startAccount.ChannelID)
	if channelID == "chatgpt" {
		refreshTok := ""
		if startAccount.Fields != nil {
			refreshTok = strings.TrimSpace(asString(startAccount.Fields["refresh_token"]))
		}
		if refreshTok == "" {
			return SingleRefreshResult{
				AccountID:  identity,
				Outcome:    RefreshOutcomeSkipped,
				Generation: r.currentGeneration(),
				Reason:     "chatgpt account missing refresh_token",
			}, nil
		}
	}

	startDigest := AccountCredentialDigest(startAccount)

	// 在所有账号池与仓库写锁之外执行上游网络续期调用。
	refreshRes, refreshErr := refresher.Refresh(ctx, startAccount.ProviderView())
	if refreshErr != nil && ctx.Err() != nil {
		return SingleRefreshResult{}, ctx.Err()
	}

	now := r.clockNow()
	apply := RefreshApply{
		Identity:           identity,
		ExpectedCredDigest: startDigest,
	}

	if refreshErr != nil {
		diag := observability.RedactAuth(refreshErr.Error(), 300)
		if isPermanentCredentialInvalid(refreshErr) {
			apply.Kind = RefreshOutcomeInvalidated
			apply.DiagnosticError = diag
		} else {
			apply.Kind = RefreshOutcomeTemporaryError
			apply.DiagnosticError = diag
		}
	} else {
		apply.Kind = RefreshOutcomeUpdated
		apply.NewAccessToken = strings.TrimSpace(refreshRes.AccessToken)
		apply.NewRefreshToken = strings.TrimSpace(refreshRes.RefreshToken)
		if channelID == "vivify" && apply.NewAccessToken != "" {
			// Vivify 凭据提取优先读取 session_token 与 cookie 中的 better-auth.session_token，
			// 续期获得新会话后必须同步更新 session_token 与 cookie，确保后续探活和生图立即生效。
			apply.NewSessionToken = apply.NewAccessToken
		}
		apply.NewIDToken = strings.TrimSpace(refreshRes.IDToken)
		apply.NewAccountID = strings.TrimSpace(refreshRes.AccountID)
		apply.NewQuota = refreshRes.Quota
		if refreshRes.Quota != nil || refreshRes.ImageQuotaUnknown {
			unk := refreshRes.ImageQuotaUnknown
			apply.NewImageQuotaUnknown = &unk
		}
	}

	return r.commitRefreshApply(ctx, apply, now)
}

func (r *TokenRefresher) commitRefreshApply(ctx context.Context, apply RefreshApply, now time.Time) (SingleRefreshResult, error) {
	// 1. 持久化仓库装配时：由 AccountsRepository 在域锁下执行 reload + CAS 校验 + 原子落盘 + Pool.Reconcile。
	if r.Durable != nil {
		commitCtx, cancel := context.WithTimeout(context.Background(), accountRestoreTimeout)
		defer cancel()
		commitRes, err := r.Durable.ApplyRefreshResult(commitCtx, apply, now)
		if err != nil {
			return SingleRefreshResult{}, err
		}
		if commitRes.Conflict {
			return SingleRefreshResult{
				AccountID:  apply.Identity,
				Outcome:    RefreshOutcomeConflict,
				Generation: commitRes.CurrentGeneration,
				Reason:     SanitizeReason(commitRes.Reason),
			}, nil
		}
		return SingleRefreshResult{
			AccountID:  apply.Identity,
			Outcome:    apply.Kind,
			Generation: commitRes.CurrentGeneration,
			Reason:     SanitizeReason(apply.DiagnosticError),
		}, nil
	}

	// 2. 纯内存号池模式：在 Pool.mu 与 repo.Apply 内执行原子 CAS 校验与原地更新。
	r.Pool.mu.Lock()
	defer r.Pool.mu.Unlock()

	current, ok := r.Pool.repo.Get(apply.Identity)
	if !ok {
		return SingleRefreshResult{
			AccountID:  apply.Identity,
			Outcome:    RefreshOutcomeConflict,
			Generation: r.Pool.appliedGeneration,
			Reason:     "account was deleted before refresh write-back",
		}, nil
	}
	if _, tomb := r.Pool.tombstones[current.Identity()]; tomb {
		return SingleRefreshResult{
			AccountID:  apply.Identity,
			Outcome:    RefreshOutcomeConflict,
			Generation: r.Pool.appliedGeneration,
			Reason:     "account was deleted before refresh write-back",
		}, nil
	}
	if IsDisabledAccount(current) {
		return SingleRefreshResult{
			AccountID:  apply.Identity,
			Outcome:    RefreshOutcomeConflict,
			Generation: r.Pool.appliedGeneration,
			Reason:     "account was disabled during refresh",
		}, nil
	}
	if apply.ExpectedCredDigest != "" && AccountCredentialDigest(current) != apply.ExpectedCredDigest {
		return SingleRefreshResult{
			AccountID:  apply.Identity,
			Outcome:    RefreshOutcomeConflict,
			Generation: r.Pool.appliedGeneration,
			Reason:     "account credentials changed concurrently",
		}, nil
	}

	// 临时网络故障/超时/5xx：绝不删除健康账号，也不修改其 status 或配额。
	if apply.Kind == RefreshOutcomeTemporaryError {
		return SingleRefreshResult{
			AccountID:  apply.Identity,
			Outcome:    RefreshOutcomeTemporaryError,
			Generation: r.Pool.appliedGeneration,
			Reason:     SanitizeReason(apply.DiagnosticError),
		}, nil
	}

	r.Pool.repo.Apply(current.Identity(), func(snap AccountSnapshot) AccountSnapshot {
		if snap.Fields == nil {
			snap.Fields = map[string]any{}
		}
		if strings.TrimSpace(snap.ID) == "" {
			snap.ID = current.Identity()
		}
		switch apply.Kind {
		case RefreshOutcomeUpdated:
			if tok := strings.TrimSpace(apply.NewAccessToken); tok != "" {
				snap.AccessToken = tok
				snap.Fields["access_token"] = tok
			}
			if rt := strings.TrimSpace(apply.NewRefreshToken); rt != "" {
				snap.Fields["refresh_token"] = rt
			}
			if sessTok := strings.TrimSpace(apply.NewSessionToken); sessTok != "" {
				applySessionTokenToFields(snap.Fields, sessTok)
			}
			if idTok := strings.TrimSpace(apply.NewIDToken); idTok != "" {
				snap.Fields["id_token"] = idTok
			}
			if accID := strings.TrimSpace(apply.NewAccountID); accID != "" && !looksLikeCredentialID(accID) {
				snap.Fields["account_id"] = accID
			}
			if ChannelIDOf(snap.SourceType, snap.ChannelID) == "chatgpt" {
				snap.Fields["source_type"] = snap.SourceType
				if snap.ChannelID != "" {
					snap.Fields["channel_id"] = snap.ChannelID
				}
				tokenReplaced := strings.TrimSpace(apply.NewAccessToken) != ""
				syncChatGPTAccountMetadata(snap.Fields, tokenReplaced, tokenReplaced)
				snap.IsCodex = asBool(snap.Fields["is_codex"])
				if pt := strings.TrimSpace(asString(snap.Fields["type"])); pt != "" {
					snap.PlanType = pt
				}
			}
			if apply.NewImageQuotaUnknown != nil {
				snap.ImageQuotaUnknown = *apply.NewImageQuotaUnknown
			}
			if apply.NewQuota != nil {
				q := *apply.NewQuota
				if q < 0 {
					q = 0
				}
				snap.Quota = q
				snap.LastRemoteChecked = now
				if !snap.ImageQuotaUnknown && q == 0 {
					if !IsDeadStatus(snap.Status) {
						snap.Status = StatusLimited
					}
				} else if IsLimitedStatus(snap.Status) || snap.Status == StatusAbnormal || snap.Status == StatusInvalid {
					snap.Status = StatusNormal
				}
			} else if snap.Status == StatusAbnormal || snap.Status == StatusInvalid {
				snap.Status = StatusNormal
			}
			snap.Fields["last_refresh_at"] = now.Format(time.RFC3339Nano)
			delete(snap.Fields, "last_refresh_error")

		case RefreshOutcomeInvalidated:
			snap.Status = StatusAbnormal
			snap.Fields["last_refresh_attempt_at"] = now.Format(time.RFC3339Nano)
			snap.Fields["last_refresh_error"] = SanitizeReason(firstNonEmptyTrim(apply.DiagnosticError, "credential permanently invalidated"))
		}
		return snap
	})
	r.Pool.cond.Broadcast()

	return SingleRefreshResult{
		AccountID:  apply.Identity,
		Outcome:    apply.Kind,
		Generation: r.Pool.appliedGeneration,
		Reason:     SanitizeReason(apply.DiagnosticError),
	}, nil
}

func (r *TokenRefresher) currentGeneration() uint64 {
	if r.Durable != nil {
		return r.Durable.Generation()
	}
	if r.Pool != nil {
		return r.Pool.AppliedGeneration()
	}
	return 0
}

// isPermanentCredentialInvalid 严格判定错误是否属于上游明确确认的不可恢复凭据吊销/失效。
// 任何网络错误、超时、代理失败、408、429 或 5xx 一律返回 false（按临时故障保留健康账号）。
func isPermanentCredentialInvalid(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, ErrTerminalCredential) {
		return true
	}
	if term, ok := err.(interface{ IsTerminal() bool }); ok {
		return term.IsTerminal()
	}
	if term, ok := err.(interface{ TerminalRefresh() bool }); ok {
		return term.TerminalRefresh()
	}

	status := 0
	if sc, ok := err.(interface{ StatusCode() int }); ok {
		status = sc.StatusCode()
	}
	if status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500 {
		return false
	}

	lower := strings.ToLower(err.Error())
	for _, token := range []string{
		"invalid_grant",
		"invalid_refresh_token",
		"refresh_token_invalidated",
		"refresh_token_reused",
		"token_revoked",
		"account_deactivated",
		"session has ended",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	if status == http.StatusUnauthorized && (strings.Contains(lower, "revoked") ||
		strings.Contains(lower, "invalidated") ||
		strings.Contains(lower, "invalid token") ||
		strings.Contains(lower, "missing access_token")) {
		return true
	}
	return false
}

// applySessionTokenToFields 将续期后的新 session_token 写入账号字段，并同步更新或清理
// cookie/cookies 中过时的 better-auth session 字段（保留 cf_clearance 等其余 cookie 项）。
func applySessionTokenToFields(fields map[string]any, newSessionToken string) {
	tok := strings.TrimSpace(newSessionToken)
	if fields == nil || tok == "" {
		return
	}
	fields["session_token"] = tok
	delete(fields, "sessionToken")
	for _, key := range []string{"cookie", "cookies"} {
		if raw, exists := fields[key]; exists && raw != nil {
			fields[key] = replaceSessionTokenInCookieValue(raw, tok)
		}
	}
}

func isSessionCookieFieldName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "__secure-better-auth.session_token", "better-auth.session_token", "session_token", "session-token":
		return true
	default:
		return false
	}
}

func replaceSessionTokenInCookieValue(raw any, newToken string) any {
	switch typed := raw.(type) {
	case nil:
		return nil
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return trimmed
		}
		if !strings.Contains(trimmed, "=") && !strings.Contains(trimmed, ";") {
			return newToken
		}
		prefix := ""
		rest := trimmed
		if strings.HasPrefix(strings.ToLower(rest), "cookie:") {
			prefix = rest[:len("cookie:")]
			rest = strings.TrimSpace(rest[len("cookie:"):])
		}
		segments := strings.Split(rest, ";")
		out := make([]string, 0, len(segments))
		replaced := false
		for _, seg := range segments {
			part := strings.TrimSpace(seg)
			if part == "" {
				continue
			}
			k, _, ok := strings.Cut(part, "=")
			if ok && isSessionCookieFieldName(k) {
				if !replaced {
					out = append(out, strings.TrimSpace(k)+"="+newToken)
					replaced = true
				}
				continue
			}
			out = append(out, part)
		}
		joined := strings.Join(out, "; ")
		if prefix != "" {
			return prefix + " " + joined
		}
		return joined
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = replaceSessionTokenInCookieValue(item, newToken)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, v := range typed {
			out[k] = v
		}
		if name := strings.TrimSpace(asString(out["name"])); name != "" && isSessionCookieFieldName(name) {
			out["value"] = newToken
			return out
		}
		for k, v := range out {
			switch {
			case k == "cookie" || k == "cookies":
				out[k] = replaceSessionTokenInCookieValue(v, newToken)
			case isSessionCookieFieldName(k):
				out[k] = newToken
			}
		}
		return out
	default:
		return raw
	}
}

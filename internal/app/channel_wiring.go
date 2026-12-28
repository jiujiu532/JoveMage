package app

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/channels/igly"
	"github.com/jiujiu532/jovemage/internal/channels/vivify"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// defaultChannelImageProviders 构造首版三个保留渠道（ChatGPT Web/Codex、Vivify、igly）的
// 纯 Go 动态图片适配器表。每次调用实时读取 config.Store 中的渠道配置（如 base_url、超时与轮询周期），
// 使启动配置与运行期 POST /api/settings 热更新保持同源。
func defaultChannelImageProviders(tr transport.Transport, store *config.Store) map[string]channels.ImageProvider {
	return map[string]channels.ImageProvider{
		chatgpt.ChannelID: dynamicChatGPTProvider{transport: tr, store: store},
		vivify.ChannelID:  dynamicVivifyProvider{transport: tr, store: store},
		igly.ChannelID:    dynamicIglyProvider{transport: tr, store: store},
	}
}

type dynamicChatGPTProvider struct {
	transport transport.Transport
	store     *config.Store
}

func (d dynamicChatGPTProvider) buildPlugin() chatgpt.Plugin {
	baseURL := channelString(d.store, chatgpt.ChannelID, "base_url")
	tokenURL := channelString(d.store, chatgpt.ChannelID, "oauth_token_url")
	var reqPort chatgpt.RequirementsPort
	if channelBool(d.store, chatgpt.ChannelID, "skip_sentinel") {
		reqPort = chatgpt.StaticRequirements{}
	} else {
		reqClient := chatgpt.NewRequirementsClient(d.transport, nil)
		reqClient.BaseURL = baseURL
		if sec, ok := channelPositiveDuration(d.store, chatgpt.ChannelID, "requirements_timeout_sec"); ok {
			reqClient.Timeout = sec
		}
		reqPort = reqClient
	}
	plugin := chatgpt.Plugin{
		Transport:     d.transport,
		Meter:         chatgpt.NewQuotaMeter(),
		Requirements:  reqPort,
		BaseURL:       baseURL,
		OAuthTokenURL: tokenURL,
	}
	if d.store != nil {
		plugin.ImageModelName = d.store.ChatGPTImageModelName()
		plugin.WebUpstreamModel = d.store.ChatGPTWebUpstreamModel()
		plugin.CodexModel = d.store.ChatGPTCodexModel()
		plugin.CodexImageModel = d.store.ChatGPTCodexImageModel()
		if codexSecs := d.store.ChatGPTCodexTimeoutSeconds(); codexSecs > 0 {
			plugin.CodexTimeout = time.Duration(codexSecs) * time.Second
		}
	}
	return plugin
}

func (d dynamicChatGPTProvider) Generate(ctx context.Context, req channels.ImageRequest) (channels.MediaResult, error) {
	return d.buildPlugin().Generate(ctx, req)
}

func (d dynamicChatGPTProvider) Edit(ctx context.Context, req channels.EditRequest) (channels.MediaResult, error) {
	return d.buildPlugin().Edit(ctx, req)
}

func (d dynamicChatGPTProvider) DownloadRecoveredAssets(
	ctx context.Context,
	req channels.ImageRequest,
	authErr *chatgpt.AssetDownloadAuthError,
) (channels.MediaResult, error) {
	return d.buildPlugin().DownloadRecoveredAssets(ctx, req, authErr)
}

var _ chatgpt.AssetDownloadRecoveryProvider = dynamicChatGPTProvider{}

type dynamicVivifyProvider struct {
	transport transport.Transport
	store     *config.Store
}

func (d dynamicVivifyProvider) Generate(ctx context.Context, req channels.ImageRequest) (channels.MediaResult, error) {
	return vivify.New(d.transport, d.store).Generate(ctx, req)
}

func (d dynamicVivifyProvider) Edit(ctx context.Context, req channels.EditRequest) (channels.MediaResult, error) {
	return vivify.New(d.transport, d.store).Edit(ctx, req)
}

func (d dynamicVivifyProvider) PollAcceptedTask(ctx context.Context, req channels.UpstreamRecoveryRequest) (channels.UpstreamRecoveryResult, error) {
	return vivify.New(d.transport, d.store).PollAcceptedTask(ctx, req)
}

var _ channels.UpstreamTaskRecoveryProvider = dynamicVivifyProvider{}

type dynamicIglyProvider struct {
	transport transport.Transport
	store     *config.Store
}

func (d dynamicIglyProvider) buildPlugin() igly.Plugin {
	opts := []igly.Option{igly.WithConfigView(d.store)}
	if d.store != nil {
		if v, ok := channelPositiveDuration(d.store, igly.ChannelID, "timeout"); ok {
			opts = append(opts, igly.WithTimeout(v))
		}
		if v, ok := channelPositiveDuration(d.store, igly.ChannelID, "poll_interval_sec"); ok {
			opts = append(opts, igly.WithPollInterval(v))
		}
		if v, ok := channelPositiveDuration(d.store, igly.ChannelID, "gen_timeout_sec"); ok {
			opts = append(opts, igly.WithPollTimeout(v))
		}
	}
	return igly.New(d.transport, opts...)
}

func (d dynamicIglyProvider) Generate(ctx context.Context, req channels.ImageRequest) (channels.MediaResult, error) {
	return d.buildPlugin().Generate(ctx, req)
}

func (d dynamicIglyProvider) Edit(ctx context.Context, req channels.EditRequest) (channels.MediaResult, error) {
	return d.buildPlugin().Edit(ctx, req)
}

func (d dynamicIglyProvider) PollAcceptedTask(ctx context.Context, req channels.UpstreamRecoveryRequest) (channels.UpstreamRecoveryResult, error) {
	return d.buildPlugin().PollAcceptedTask(ctx, req)
}

var _ channels.UpstreamTaskRecoveryProvider = dynamicIglyProvider{}

// defaultCredentialRefresherResolver 构造已有账号授权续期解析器（仅维护已有账号，绝不触发注册或自动补号）。
// 所有出站续期请求统一经由 proxy.Resolver 解析代理出口，强制代理失效时直接失败，严禁静默回退直连。
func defaultCredentialRefresherResolver(
	tr transport.Transport,
	store *config.Store,
	proxyResolver *proxy.Resolver,
) func(accounts.AccountSnapshot) (channels.CredentialRefresher, bool) {
	return func(snap accounts.AccountSnapshot) (channels.CredentialRefresher, bool) {
		ch := accounts.ChannelIDOf(snap.SourceType, snap.ChannelID)
		var inner channels.CredentialRefresher
		switch ch {
		case chatgpt.ChannelID:
			p := (dynamicChatGPTProvider{transport: tr, store: store}).buildPlugin()
			inner = p.Refresher()
		case vivify.ChannelID:
			inner = vivify.New(tr, store).Refresher()
		default:
			return nil, false
		}
		return proxiedCredentialRefresher{
			channelID:     ch,
			snapshot:      snap,
			proxyResolver: proxyResolver,
			inner:         inner,
		}, true
	}
}

type proxiedCredentialRefresher struct {
	channelID     string
	snapshot      accounts.AccountSnapshot
	proxyResolver *proxy.Resolver
	inner         channels.CredentialRefresher
}

func (p proxiedCredentialRefresher) Normalize(raw any) (channels.Credential, error) {
	return p.inner.Normalize(raw)
}

func (p proxiedCredentialRefresher) Refresh(ctx context.Context, account map[string]any) (channels.RefreshResult, error) {
	enriched, err := injectResolvedProxy(account, p.snapshot, p.proxyResolver, p.channelID, "refresh")
	if err != nil {
		return channels.RefreshResult{}, err
	}
	return p.inner.Refresh(ctx, enriched)
}

// defaultChannelProbeResolver 构造三个保留渠道（ChatGPT、Vivify、igly）的远端额度探测解析器，
// 贯通管理端 POST /api/accounts/probe 与 ProbeRefresher：
//   - 所有探测请求统一通过共享 proxy.Resolver 解析账号/分组/全局代理出口（保留 round_robin 游标与健康状态），代理不可用时立即返回 ProbeUnreachable（0 直连）；
//   - ChatGPT 账号若仅持 refresh_token（或 access_token 已过期返回 ProbeInvalid 且持有 refresh_token），
//     自动调用单飞 TokenRefresher 续期后重试一次探活。
func defaultChannelProbeResolver(
	tr transport.Transport,
	store *config.Store,
	proxyResolver *proxy.Resolver,
	tokenRefresher *accounts.TokenRefresher,
) func(accounts.AccountSnapshot) (channels.QuotaProbe, bool) {
	return func(snap accounts.AccountSnapshot) (channels.QuotaProbe, bool) {
		ch := accounts.ChannelIDOf(snap.SourceType, snap.ChannelID)
		switch ch {
		case chatgpt.ChannelID, vivify.ChannelID, igly.ChannelID:
			return proxiedQuotaProbe{
				channelID:      ch,
				snapshot:       snap,
				transport:      tr,
				store:          store,
				proxyResolver:  proxyResolver,
				tokenRefresher: tokenRefresher,
			}, true
		default:
			return nil, false
		}
	}
}

type proxiedQuotaProbe struct {
	channelID      string
	snapshot       accounts.AccountSnapshot
	transport      transport.Transport
	store          *config.Store
	proxyResolver  *proxy.Resolver
	tokenRefresher *accounts.TokenRefresher
}

func (p proxiedQuotaProbe) buildInner() channels.QuotaProbe {
	switch p.channelID {
	case chatgpt.ChannelID:
		return (dynamicChatGPTProvider{transport: p.transport, store: p.store}).buildPlugin().MeProbe()
	case vivify.ChannelID:
		return vivify.New(p.transport, p.store).QuotaProbe()
	case igly.ChannelID:
		return (dynamicIglyProvider{transport: p.transport, store: p.store}).buildPlugin().QuotaProbe()
	default:
		return nil
	}
}

func (p proxiedQuotaProbe) Probe(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
	res, _, err := p.ProbeWithLatestSnapshot(ctx, account)
	return res, err
}

// ProbeWithLatestSnapshot 实现 accounts.RefreshedSnapshotProbe：
// 当 ChatGPT 探活内部完成合法单飞 OAuth 续期并使用新 token 探测时，同时返回续期后的最新账号快照，
// 供 ProbeRefresher 用该最新凭据指纹提交探活结果，避免误判为陈旧探活而丢弃。
func (p proxiedQuotaProbe) ProbeWithLatestSnapshot(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, *accounts.AccountSnapshot, error) {
	inner := p.buildInner()
	if inner == nil {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable}, nil, nil
	}
	enriched, err := injectResolvedProxy(account, p.snapshot, p.proxyResolver, p.channelID, "probe")
	if err != nil {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable}, nil, err
	}

	var latestSnap *accounts.AccountSnapshot
	canRefresh := p.channelID == chatgpt.ChannelID &&
		p.tokenRefresher != nil &&
		p.snapshot.Identity() != "" &&
		snapshotHasRefreshToken(p.snapshot)

	// 若 ChatGPT 账号尚未换取短期 access_token 但持有 refresh_token，先单飞换取再探活。
	if canRefresh && strings.TrimSpace(anyString(enriched["access_token"])) == "" {
		if refreshedView, updatedSnap, ok := refreshAndReloadProbeView(ctx, p.tokenRefresher, p.snapshot.Identity(), p.proxyResolver, p.channelID); ok {
			enriched = refreshedView
			snapCopy := updatedSnap
			latestSnap = &snapCopy
		}
	}

	res, probeErr := inner.Probe(ctx, enriched)
	if canRefresh && res.Outcome == channels.ProbeInvalid && ctx.Err() == nil {
		if refreshedView, updatedSnap, ok := refreshAndReloadProbeView(ctx, p.tokenRefresher, p.snapshot.Identity(), p.proxyResolver, p.channelID); ok {
			snapCopy := updatedSnap
			latestSnap = &snapCopy
			retryRes, retryErr := inner.Probe(ctx, refreshedView)
			return retryRes, latestSnap, retryErr
		}
	}
	return res, latestSnap, probeErr
}

func refreshAndReloadProbeView(
	ctx context.Context,
	refresher *accounts.TokenRefresher,
	accountID string,
	proxyResolver *proxy.Resolver,
	channelID string,
) (map[string]any, accounts.AccountSnapshot, bool) {
	var zero accounts.AccountSnapshot
	if refresher == nil || refresher.Pool == nil || strings.TrimSpace(accountID) == "" {
		return nil, zero, false
	}
	res, err := refresher.RefreshAccount(ctx, accountID)
	if err != nil || res.Outcome != accounts.RefreshOutcomeUpdated {
		return nil, zero, false
	}
	updated, ok := refresher.Pool.GetAccount(accountID)
	if !ok {
		return nil, zero, false
	}
	enriched, proxyErr := injectResolvedProxy(updated.ProbeView(), updated, proxyResolver, channelID, "probe")
	if proxyErr != nil {
		return nil, zero, false
	}
	return enriched, updated, true
}

func snapshotHasRefreshToken(snap accounts.AccountSnapshot) bool {
	if snap.Fields == nil {
		return false
	}
	return strings.TrimSpace(anyString(snap.Fields["refresh_token"])) != ""
}

// injectResolvedProxy 用共享 proxy.Resolver 将账号/账号组/全局代理配置解析为具体出口 URL、RequireProxy 与 SkipSSLVerify，
// 写入全新克隆的 account 视图。当代理配置要求走代理但出口不可解析或分组为空时直接返回错误，严禁回退直连。
func injectResolvedProxy(
	account map[string]any,
	snap accounts.AccountSnapshot,
	proxyResolver *proxy.Resolver,
	channelID string,
	resource string,
) (map[string]any, error) {
	cloned := make(map[string]any, len(account)+5)
	for k, v := range account {
		cloned[k] = v
	}

	rawProxy := strings.TrimSpace(anyString(cloned["proxy"]))
	if rawProxy == "" && snap.Fields != nil {
		rawProxy = strings.TrimSpace(anyString(snap.Fields["proxy"]))
	}
	groupID := firstNonEmptyString(
		anyString(cloned["group_id"]),
		anyString(cloned["account_group_id"]),
		anyString(cloned["group"]),
	)
	if groupID == "" && snap.Fields != nil {
		groupID = firstNonEmptyString(
			anyString(snap.Fields["group_id"]),
			anyString(snap.Fields["account_group_id"]),
			anyString(snap.Fields["group"]),
		)
	}
	explicitRequire := anyBool(cloned["require_proxy"]) || anyBool(cloned["requireProxy"])
	if !explicitRequire && snap.Fields != nil {
		explicitRequire = anyBool(snap.Fields["require_proxy"]) || anyBool(snap.Fields["requireProxy"])
	}

	resolver := proxyResolver
	if resolver == nil {
		resolver = proxy.NewResolver(nil, nil)
	}
	profile := resolver.Resolve(proxy.ResolveOptions{
		Account: proxy.AccountRef{
			Proxy:   rawProxy,
			GroupID: groupID,
		},
		Upstream: true,
		Isolation: proxy.Isolation{
			Channel:  channelID,
			Resource: resource,
		},
	})
	proxyURL, requireProxy, err := profile.TransportProxy()
	if err != nil {
		return nil, err
	}
	if explicitRequire && strings.TrimSpace(proxyURL) == "" {
		return nil, transport.ErrProxyRequired
	}
	cloned["proxy"] = proxyURL
	cloned["require_proxy"] = requireProxy || explicitRequire
	if profile.SkipSSLVerify {
		cloned["skip_ssl_verify"] = true
	}
	return cloned, nil
}

func configSkipSSLVerify(store *config.Store) bool {
	if store == nil {
		return false
	}
	raw := store.Raw()
	if len(raw) == 0 {
		return false
	}
	if anyBool(raw["skip_ssl_verify"]) {
		return true
	}
	if pr, ok := raw["proxy_runtime"].(map[string]any); ok && pr != nil {
		if anyBool(pr["skip_ssl_verify"]) {
			return true
		}
	}
	return false
}

func channelString(store *config.Store, channelID, key string) string {
	if store == nil {
		return ""
	}
	v, ok := store.ChannelValue(channelID, key)
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(anyString(v))
}

func channelBool(store *config.Store, channelID, key string) bool {
	if store == nil {
		return false
	}
	v, ok := store.ChannelValue(channelID, key)
	if !ok || v == nil {
		return false
	}
	return anyBool(v)
}

func channelPositiveDuration(store *config.Store, channelID, key string) (time.Duration, bool) {
	if store == nil {
		return 0, false
	}
	v, ok := store.ChannelValue(channelID, key)
	if !ok || v == nil {
		return 0, false
	}
	switch typed := v.(type) {
	case int:
		if typed > 0 {
			return time.Duration(typed) * time.Second, true
		}
	case int64:
		if typed > 0 {
			return time.Duration(typed) * time.Second, true
		}
	case float64:
		if typed > 0 {
			return time.Duration(typed * float64(time.Second)), true
		}
	case string:
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64); err == nil && parsed > 0 {
			return time.Duration(parsed * float64(time.Second)), true
		}
	}
	return 0, false
}

func anyString(v any) string {
	switch typed := v.(type) {
	case nil:
		return ""
	case string:
		return typed
	default:
		return ""
	}
}

func anyBool(v any) bool {
	switch typed := v.(type) {
	case bool:
		return typed
	case int:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "y", "on":
			return true
		}
	}
	return false
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

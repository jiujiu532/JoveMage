package chatgpt

import (
	"strings"

	"github.com/jiujiu532/jovemage/internal/observability"
)

// resolveEgress 合并请求级与账号级代理出口配置。
// 当显式要求代理（explicitRequire 或 account["require_proxy"] 为真）时，
// 传输层在代理缺失或故障时绝不静默回退直连（R6 / AC6）。
func resolveEgress(explicitProxy string, explicitRequire bool, account map[string]any) (proxyURL string, requireProxy bool) {
	explicit := strings.TrimSpace(explicitProxy)
	accProxy := ""
	accRequire := false
	if account != nil {
		accProxy = strings.TrimSpace(asString(account["proxy"]))
		accRequire = asBool(account["require_proxy"])
	}

	switch {
	case explicit != "":
		if !strings.EqualFold(explicit, "direct") {
			proxyURL = explicit
		}
	case accProxy != "" && !strings.EqualFold(accProxy, "direct") && !strings.EqualFold(accProxy, "global"):
		proxyURL = accProxy
	}

	requireProxy = explicitRequire || accRequire
	return proxyURL, requireProxy
}

// resolveAccountEgress 从账号属性字典中提取代理地址与强制代理标志。
func resolveAccountEgress(account map[string]any) (proxyURL string, requireProxy bool) {
	return resolveEgress("", false, account)
}

// mergeAccountView 克隆账号字典并无条件覆写本次调用生效的 access_token、proxy、require_proxy 与 skip_ssl_verify，
// 确保下游 Requirements / PoW 预检与主请求遵守完全一致的出口约束（含显式 "direct" 覆盖旧账号代理场景）。
func mergeAccountView(account map[string]any, accessToken, proxyURL string, requireProxy, skipSSLVerify bool) map[string]any {
	view := cloneMap(account)
	if strings.TrimSpace(accessToken) != "" {
		view["access_token"] = strings.TrimSpace(accessToken)
	}
	view["proxy"] = strings.TrimSpace(proxyURL)
	view["require_proxy"] = requireProxy
	if skipSSLVerify || asBool(view["skip_ssl_verify"]) {
		view["skip_ssl_verify"] = true
	}
	return view
}

// collectSecrets 汇总本次请求涉及的敏感凭据子串，用于错误与诊断消息强制脱敏。
func collectSecrets(accessToken, proxyURL string, account map[string]any) []string {
	var secrets []string
	add := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		for _, existing := range secrets {
			if existing == trimmed {
				return
			}
		}
		secrets = append(secrets, trimmed)
	}

	add(accessToken)
	add(proxyURL)
	// 提取代理 URL 中的 userinfo 与密码部分
	if atIdx := strings.Index(proxyURL, "@"); atIdx > 0 {
		prefix := proxyURL[:atIdx]
		if schemeIdx := strings.Index(prefix, "://"); schemeIdx >= 0 {
			userinfo := prefix[schemeIdx+3:]
			add(userinfo)
			for _, part := range strings.SplitN(userinfo, ":", 2) {
				if len(strings.TrimSpace(part)) >= 3 {
					add(part)
				}
			}
		}
	}

	if account != nil {
		for _, key := range []string{"access_token", "token", "refresh_token", "cookie", "session_token", "id_token", "proxy"} {
			val := strings.TrimSpace(asString(account[key]))
			if val != "" && !strings.EqualFold(val, "direct") && !strings.EqualFold(val, "global") {
				add(val)
			}
		}
	}
	return secrets
}

// sanitizeWithSecrets 使用通用鉴权脱敏器并剔除已知敏感凭据原值。
func sanitizeWithSecrets(text string, secrets ...string) string {
	cleaned := strings.TrimSpace(text)
	for _, s := range secrets {
		trimmed := strings.TrimSpace(s)
		if trimmed != "" {
			cleaned = strings.ReplaceAll(cleaned, trimmed, "[REDACTED]")
		}
	}
	return observability.RedactAuth(cleaned, 300)
}

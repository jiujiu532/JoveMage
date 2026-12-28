package httpapi

import (
	"context"
	"net/http"

	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/proxy"
)

// handleAPIProxy 返回代理注册表的只读脱敏投影。
//
// 只读：不创建/修改/删除 group、profile、account group、runtime 或 clearance，
// 不触发 health/test/lease 等会访问外部网络或改变状态的写操作。
// 输出经由 proxy.RegistrySnapshot.Public() 投影，URL 中的 userinfo 被
// [REDACTED]@ 替换，token/cookie/clearance/password 一律不返回明文。
func (s *Server) handleAPIProxy(w http.ResponseWriter, r *http.Request) {
	if !s.adminReadOnly(w, r) {
		return
	}
	snapshot := s.proxyRegistry().Snapshot().Public()
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, snapshot)
}

// handleAPIProxyProfiles 兼容 Python GET /api/proxy/profiles 的 admin 编辑读取：
// 返回 raw 配置中的 proxy_profiles 完整列表（含 proxy URL），供现有 Vue 管理台
// 回显/编辑。端点仅管理员会话可访问；公共概览投影仍走 /api/proxy 的脱敏
// snapshot（has_proxy + masked_url）。POST 分支在 admin_proxy.go 实现。
func (s *Server) handleAPIProxyProfiles(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.handleAPIProxyProfilesGet(w, r)
	case http.MethodPost:
		s.handleAPIProxyProfileUpsert(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

func (s *Server) handleAPIProxyProfilesGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"profiles": maskProxyProfileList(s.proxyProfilesRaw())})
}

// handleAPIProxyGroups 兼容 Python GET /api/proxy/groups 的 admin 编辑读取：
// 返回 raw 配置中的 proxy_groups 完整列表（含 node url），供现有 Vue 管理台
// 回显/编辑。POST 分支在 admin_proxy.go 实现。
func (s *Server) handleAPIProxyGroups(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.handleAPIProxyGroupsGet(w, r)
	case http.MethodPost:
		s.handleAPIProxyGroupUpsert(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

func (s *Server) handleAPIProxyGroupsGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"groups": maskProxyGroupList(s.proxyGroupsRaw())})
}

// handleAPIProxyRuntime 返回脱敏的运行配置与运行状态（兼容 Python GET /api/proxy/runtime）。
// runtime 经 RuntimeSettings.Public() 投影；status 经 GroupRegistry.RuntimeStatus() 投影。
// 不回传 proxy userinfo、cookie、cf_clearance、user_agent 或 flaresolverr url 明文。
func (s *Server) handleAPIProxyRuntime(w http.ResponseWriter, r *http.Request) {
	if !s.adminReadOnly(w, r) {
		return
	}
	snapshot := s.proxyRegistry().Snapshot().Public()
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"runtime": snapshot.Runtime,
		"status":  s.proxyRegistry().RuntimeStatus(),
	})
}

func (s *Server) proxyRegistry() *proxy.GroupRegistry {
	if s == nil {
		return proxy.NewGroupRegistry()
	}
	s.runtimeMu.RLock()
	reg := s.Proxy
	s.runtimeMu.RUnlock()
	if reg == nil {
		return proxy.NewGroupRegistry()
	}
	return reg
}

// proxyProfilesRaw 返回 raw config 的 proxy_profiles 完整列表（admin 编辑读取）。
func (s *Server) proxyProfilesRaw() []map[string]any {
	cfg := s.config()
	if cfg == nil {
		return []map[string]any{}
	}
	if profiles := cfg.ProxyProfiles(); profiles != nil {
		return profiles
	}
	return []map[string]any{}
}

// proxyGroupsRaw 返回 raw config 的 proxy_groups 完整列表（admin 编辑读取）。
func (s *Server) proxyGroupsRaw() []map[string]any {
	cfg := s.config()
	if cfg == nil {
		return []map[string]any{}
	}
	if groups := cfg.ProxyGroups(); groups != nil {
		return groups
	}
	return []map[string]any{}
}

// reloadProxyRegistry 在 proxy 写成功后就地刷新唯一内存注册表，保证 /api/proxy 聚合与
// runtime 投影与写状态同源，并保持组合根注入给其他 consumer 的 registry 指针稳定。
// SQL 模式下同步回填 jm_account_groups，避免配置刷新清掉数据库托管的账号组代理绑定。
func (s *Server) reloadProxyRegistry() {
	cfg := s.config()
	if cfg == nil {
		return
	}
	raw := cfg.Raw()
	s.runtimeMu.RLock()
	grpRepo := s.AccountGroups
	accRepo := s.AccountsRepo
	reg := s.Proxy
	s.runtimeMu.RUnlock()
	if reader, ok := grpRepo.(sqlAccountGroupsReader); ok && reader != nil {
		if groups, err := reader.LoadAccountGroups(context.Background()); err == nil {
			raw["account_groups"] = groups
		}
	} else if reader, ok := accRepo.(sqlAccountGroupsReader); ok && reader != nil {
		if groups, err := reader.LoadAccountGroups(context.Background()); err == nil {
			raw["account_groups"] = groups
		}
	}
	if reg == nil {
		s.runtimeMu.Lock()
		if s.Proxy == nil {
			s.Proxy = proxy.LoadGroupRegistry(raw)
			s.runtimeMu.Unlock()
			return
		}
		reg = s.Proxy
		s.runtimeMu.Unlock()
	}
	reg.ReloadFromConfig(raw)
}

// maskProxyProfileItem 对单条代理 profile 的 proxy URL 脱敏 userinfo（R6：代理凭据不进入应用响应）。
func maskProxyProfileItem(item map[string]any) map[string]any {
	if item == nil {
		return nil
	}
	out := make(map[string]any, len(item))
	for k, v := range item {
		out[k] = v
	}
	if rawURL, ok := out["proxy"].(string); ok && rawURL != "" {
		out["proxy"] = proxy.MaskProxyCredentials(rawURL)
	}
	return out
}

func maskProxyProfileList(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		out = append(out, maskProxyProfileItem(item))
	}
	return out
}

// maskProxyGroupItem 对单条代理分组内所有节点的 url 脱敏 userinfo（R6）。
func maskProxyGroupItem(item map[string]any) map[string]any {
	if item == nil {
		return nil
	}
	out := make(map[string]any, len(item))
	for k, v := range item {
		out[k] = v
	}
	rawNodes := proxy.ConfigList(out["nodes"])
	maskedNodes := make([]map[string]any, 0, len(rawNodes))
	for _, node := range rawNodes {
		nodeCopy := make(map[string]any, len(node))
		for nk, nv := range node {
			nodeCopy[nk] = nv
		}
		if u, ok := nodeCopy["url"].(string); ok && u != "" {
			nodeCopy["url"] = proxy.MaskProxyCredentials(u)
		}
		maskedNodes = append(maskedNodes, nodeCopy)
	}
	out["nodes"] = maskedNodes
	return out
}

func maskProxyGroupList(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		out = append(out, maskProxyGroupItem(item))
	}
	return out
}

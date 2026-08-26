package httpapi

import (
	"net/http"

	"github.com/jiujiu532/jovemage/internal/auth"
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
// 回显/编辑。端点仅 admin 可访问；普通 user 与公共投影仍走 /api/proxy 的脱敏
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
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"profiles": s.proxyProfilesRaw()})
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
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"groups": s.proxyGroupsRaw()})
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
	if s == nil || s.Proxy == nil {
		return proxy.NewGroupRegistry()
	}
	return s.Proxy
}

// proxyProfilesRaw 返回 raw config 的 proxy_profiles 完整列表（admin 编辑读取）。
func (s *Server) proxyProfilesRaw() []map[string]any {
	if s.Config == nil {
		return []map[string]any{}
	}
	if profiles := s.Config.ProxyProfiles(); profiles != nil {
		return profiles
	}
	return []map[string]any{}
}

// proxyGroupsRaw 返回 raw config 的 proxy_groups 完整列表（admin 编辑读取）。
func (s *Server) proxyGroupsRaw() []map[string]any {
	if s.Config == nil {
		return []map[string]any{}
	}
	if groups := s.Config.ProxyGroups(); groups != nil {
		return groups
	}
	return []map[string]any{}
}

// reloadProxyRegistry 在 proxy 写成功后就地刷新唯一内存注册表，保证 /api/proxy 聚合与
// runtime 投影与写状态同源，并保持组合根注入给其他 consumer 的 registry 指针稳定。
func (s *Server) reloadProxyRegistry() {
	if s.Config == nil {
		return
	}
	if s.Proxy == nil {
		s.Proxy = proxy.LoadGroupRegistry(s.Config.Raw())
		return
	}
	s.Proxy.ReloadFromConfig(s.Config.Raw())
}

package httpapi

import (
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

// handleAPIProxyProfiles 返回脱敏的命名代理配置列表（兼容 Python GET /api/proxy/profiles）。
// 输出经 GroupRegistry 的 PublicNamedProfile 投影：has_proxy + masked_url，不返回完整 proxy URL。
func (s *Server) handleAPIProxyProfiles(w http.ResponseWriter, r *http.Request) {
	if !s.adminReadOnly(w, r) {
		return
	}
	snapshot := s.proxyRegistry().Snapshot().Public()
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"profiles": snapshot.NamedProfiles})
}

// handleAPIProxyGroups 返回脱敏的代理组列表（兼容 Python GET /api/proxy/groups）。
// 输出经 GroupRegistry 的 PublicGroup/PublicNode 投影：节点只含 has_url + masked_url，
// 不返回 node.url / userinfo。
func (s *Server) handleAPIProxyGroups(w http.ResponseWriter, r *http.Request) {
	if !s.adminReadOnly(w, r) {
		return
	}
	snapshot := s.proxyRegistry().Snapshot().Public()
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"groups": snapshot.Groups})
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

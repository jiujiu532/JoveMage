package proxy

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrGroupIDRequired      = errors.New("proxy group id is required")
	ErrGroupAlreadyExists   = errors.New("proxy group already exists")
	ErrGroupNotFound        = errors.New("proxy group not found")
	ErrProfileIDRequired    = errors.New("proxy profile id is required")
	ErrProfileAlreadyExists = errors.New("proxy profile already exists")
	ErrProfileNotFound      = errors.New("proxy profile not found")
)

// GroupRegistry 是内存 CRUD/normalize 快照。不写 data/ 或 config.json。
type GroupRegistry struct {
	mu            sync.RWMutex
	groups        map[string]Group
	profiles      map[string]NamedProfile
	accountGroups map[string]AccountGroup
	defaultRef    string
	fallbackRef   string
	runtime       RuntimeSettings
}

func NewGroupRegistry() *GroupRegistry {
	return &GroupRegistry{
		groups:        map[string]Group{},
		profiles:      map[string]NamedProfile{},
		accountGroups: map[string]AccountGroup{},
		runtime: RuntimeSettings{
			EgressMode:              EgressModeDirect,
			ResetSessionStatusCodes: []int{403},
		},
	}
}

// ReloadFromConfig 在不替换注册表指针的前提下，用 raw config 的归一化结果整体刷新状态。
// 组合根、resolver 或后续 lease/runtime consumer 可长期持有同一 *GroupRegistry；proxy
// 写成功后必须调用本方法，而非创建并发布第二个 registry 实例。
func (r *GroupRegistry) ReloadFromConfig(raw map[string]any) {
	if r == nil {
		return
	}
	loaded := RegistryFromConfig(raw)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.groups = loaded.groups
	r.profiles = loaded.profiles
	r.accountGroups = loaded.accountGroups
	r.defaultRef = loaded.defaultRef
	r.fallbackRef = loaded.fallbackRef
	r.runtime = loaded.runtime
}

func (r *GroupRegistry) UpsertGroup(group Group) (Group, error) {
	normalized, err := normalizeGroup(group)
	if err != nil {
		return Group{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.groups[normalized.ID] = normalized
	return normalized.Clone(), nil
}

func (r *GroupRegistry) CreateGroup(group Group) (Group, error) {
	normalized, err := normalizeGroup(group)
	if err != nil {
		return Group{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.groups[normalized.ID]; exists {
		return Group{}, ErrGroupAlreadyExists
	}
	r.groups[normalized.ID] = normalized
	return normalized.Clone(), nil
}

func (r *GroupRegistry) DeleteGroup(id string) error {
	id = slugID(stripPrefix(id, "group:"))
	if id == "" {
		return ErrGroupIDRequired
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.groups[id]; !ok {
		return ErrGroupNotFound
	}
	delete(r.groups, id)
	return nil
}

func (r *GroupRegistry) Group(id string) (Group, bool) {
	id = slugID(stripPrefix(id, "group:"))
	r.mu.RLock()
	defer r.mu.RUnlock()
	group, ok := r.groups[id]
	if !ok {
		return Group{}, false
	}
	return group.Clone(), true
}

func (r *GroupRegistry) Groups() []Group {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Group, 0, len(r.groups))
	for _, group := range r.groups {
		out = append(out, group.Clone())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (r *GroupRegistry) UpsertNamedProfile(profile NamedProfile) (NamedProfile, error) {
	normalized, err := normalizeNamedProfile(profile)
	if err != nil {
		return NamedProfile{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.profiles[normalized.ID] = normalized
	return normalized, nil
}

func (r *GroupRegistry) CreateNamedProfile(profile NamedProfile) (NamedProfile, error) {
	normalized, err := normalizeNamedProfile(profile)
	if err != nil {
		return NamedProfile{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.profiles[normalized.ID]; exists {
		return NamedProfile{}, ErrProfileAlreadyExists
	}
	r.profiles[normalized.ID] = normalized
	return normalized, nil
}

// DeleteNamedProfile 删除命名 profile；不存在时返回 ErrProfileNotFound。
func (r *GroupRegistry) DeleteNamedProfile(id string) error {
	id = slugID(stripPrefix(id, "profile:"))
	if id == "" {
		return ErrProfileIDRequired
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.profiles[id]; !ok {
		return ErrProfileNotFound
	}
	delete(r.profiles, id)
	return nil
}

func (r *GroupRegistry) NamedProfile(id string) (NamedProfile, bool) {
	id = slugID(stripPrefix(id, "profile:"))
	r.mu.RLock()
	defer r.mu.RUnlock()
	profile, ok := r.profiles[id]
	if !ok {
		return NamedProfile{}, false
	}
	return profile.Clone(), true
}

func (r *GroupRegistry) NamedProfiles() []NamedProfile {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]NamedProfile, 0, len(r.profiles))
	for _, profile := range r.profiles {
		out = append(out, profile.Clone())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (r *GroupRegistry) SetAccountGroup(group AccountGroup) {
	id := slugID(group.ID)
	if id == "" {
		return
	}
	group.ID = id
	group.Proxy = strings.TrimSpace(group.Proxy)
	group.ProxyGroupID = slugID(stripPrefix(group.ProxyGroupID, "group:"))
	_, flag, off := resolvedEnable(group.Enabled, group.Disabled)
	group.Enabled = flag
	group.Disabled = off
	r.mu.Lock()
	defer r.mu.Unlock()
	r.accountGroups[id] = group
}

func (r *GroupRegistry) AccountGroup(id string) (AccountGroup, bool) {
	id = slugID(id)
	r.mu.RLock()
	defer r.mu.RUnlock()
	group, ok := r.accountGroups[id]
	return group, ok
}

func (r *GroupRegistry) SetDefaultReference(value string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.defaultRef = strings.TrimSpace(value)
}

func (r *GroupRegistry) DefaultReference() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.defaultRef
}

// SetFallbackReference 保存 fallback_proxy 引用；内部保留原始值，公共投影统一脱敏。
func (r *GroupRegistry) SetFallbackReference(value string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fallbackRef = strings.TrimSpace(value)
}

func (r *GroupRegistry) FallbackReference() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.fallbackRef
}

func (r *GroupRegistry) SetRuntime(runtime RuntimeSettings) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runtime = normalizeRuntime(runtime)
}

func (r *GroupRegistry) Runtime() RuntimeSettings {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.runtime.Clone()
}

// RuntimeStatus 解析默认 upstream profile 并返回脱敏运行状态（只读）。
// 不触发网络探活/测试/lease，不写任何持久化；输出对齐 Python
// proxy_service.get_runtime_status() 的兼容投影。
func (r *GroupRegistry) RuntimeStatus() PublicRuntimeStatus {
	profile := NewResolver(r, NewSelector(nil, nil)).Resolve(ResolveOptions{Upstream: true})
	return publicRuntimeStatus(profile)
}

func (r *GroupRegistry) Snapshot() RegistrySnapshot {
	return RegistrySnapshot{
		Groups:        r.Groups(),
		NamedProfiles: r.NamedProfiles(),
		DefaultRef:    r.DefaultReference(),
		FallbackRef:   r.FallbackReference(),
		Runtime:       r.Runtime(),
		AccountGroups: r.accountGroupList(),
	}
}

func (r *GroupRegistry) accountGroupList() []AccountGroup {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]AccountGroup, 0, len(r.accountGroups))
	for _, group := range r.accountGroups {
		out = append(out, group)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (r *GroupRegistry) lookupGroup(id string) (Group, bool) {
	id = slugID(stripPrefix(id, "group:"))
	r.mu.RLock()
	defer r.mu.RUnlock()
	group, ok := r.groups[id]
	if !ok {
		return Group{}, false
	}
	return group.Clone(), true
}

func (r *GroupRegistry) lookupNamedProfile(id string) (NamedProfile, bool) {
	id = slugID(stripPrefix(id, "profile:"))
	r.mu.RLock()
	defer r.mu.RUnlock()
	profile, ok := r.profiles[id]
	if !ok {
		return NamedProfile{}, false
	}
	return profile.Clone(), true
}

type RegistrySnapshot struct {
	Groups        []Group
	NamedProfiles []NamedProfile
	AccountGroups []AccountGroup
	DefaultRef    string
	FallbackRef   string
	Runtime       RuntimeSettings
}

type PublicNode struct {
	ID                    string    `json:"id"`
	Name                  string    `json:"name"`
	Enabled               bool      `json:"enabled"`
	HasURL                bool      `json:"has_url"`
	MaskedURL             string    `json:"masked_url"`
	ImageConcurrencyLimit int       `json:"image_concurrency_limit"`
	LastLatencyMS         int       `json:"last_latency_ms,omitempty"`
	FailCount             int       `json:"fail_count,omitempty"`
	LastError             string    `json:"last_error,omitempty"`
	LastCheckedAt         time.Time `json:"last_checked_at,omitempty"`
	LastErrorAt           time.Time `json:"last_error_at,omitempty"`
	CooldownUntil         time.Time `json:"cooldown_until,omitempty"`
}

type PublicGroup struct {
	ID                      string       `json:"id"`
	Name                    string       `json:"name"`
	Enabled                 bool         `json:"enabled"`
	Strategy                string       `json:"strategy"`
	RotationIntervalMinutes float64      `json:"rotation_interval_minutes"`
	Notes                   string       `json:"notes,omitempty"`
	Nodes                   []PublicNode `json:"nodes"`
}

type PublicNamedProfile struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Enabled   bool   `json:"enabled"`
	HasProxy  bool   `json:"has_proxy"`
	MaskedURL string `json:"masked_url"`
	Notes     string `json:"notes,omitempty"`
}

type PublicAccountGroup struct {
	ID           string `json:"id"`
	Enabled      bool   `json:"enabled"`
	HasProxy     bool   `json:"has_proxy"`
	MaskedProxy  string `json:"masked_proxy"`
	ProxyGroupID string `json:"proxy_group_id,omitempty"`
}

type PublicRegistrySnapshot struct {
	Groups        []PublicGroup         `json:"groups"`
	NamedProfiles []PublicNamedProfile  `json:"named_profiles"`
	AccountGroups []PublicAccountGroup  `json:"account_groups"`
	DefaultRef    string                `json:"default_ref"`
	FallbackRef   string                `json:"fallback_ref"`
	Runtime       PublicRuntimeSettings `json:"runtime"`
}

func (s RegistrySnapshot) Public() PublicRegistrySnapshot {
	groups := make([]PublicGroup, 0, len(s.Groups))
	for _, group := range s.Groups {
		groups = append(groups, publicGroup(group))
	}
	profiles := make([]PublicNamedProfile, 0, len(s.NamedProfiles))
	for _, profile := range s.NamedProfiles {
		profiles = append(profiles, publicNamedProfile(profile))
	}
	accountGroups := make([]PublicAccountGroup, 0, len(s.AccountGroups))
	for _, group := range s.AccountGroups {
		accountGroups = append(accountGroups, publicAccountGroup(group))
	}
	return PublicRegistrySnapshot{
		Groups:        groups,
		NamedProfiles: profiles,
		AccountGroups: accountGroups,
		DefaultRef:    maskReference(s.DefaultRef),
		FallbackRef:   maskReference(s.FallbackRef),
		Runtime:       s.Runtime.Public(),
	}
}

func (s RegistrySnapshot) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.Public())
}

func publicGroup(group Group) PublicGroup {
	nodes := make([]PublicNode, 0, len(group.Nodes))
	for _, node := range group.Nodes {
		nodes = append(nodes, PublicNode{
			ID:                    node.ID,
			Name:                  node.Name,
			Enabled:               node.IsEnabled(),
			HasURL:                strings.TrimSpace(node.URL) != "",
			MaskedURL:             MaskProxyURL(node.URL),
			ImageConcurrencyLimit: node.ImageConcurrencyLimit,
			LastLatencyMS:         node.LastLatencyMS,
			FailCount:             node.FailCount,
			LastError:             node.LastError,
			LastCheckedAt:         node.LastCheckedAt,
			LastErrorAt:           node.LastErrorAt,
			CooldownUntil:         node.CooldownUntil,
		})
	}
	return PublicGroup{
		ID:                      group.ID,
		Name:                    group.Name,
		Enabled:                 group.IsEnabled(),
		Strategy:                group.Strategy,
		RotationIntervalMinutes: group.RotationIntervalMinutes,
		Notes:                   group.Notes,
		Nodes:                   nodes,
	}
}

func publicNamedProfile(profile NamedProfile) PublicNamedProfile {
	return PublicNamedProfile{
		ID:        profile.ID,
		Name:      profile.Name,
		Enabled:   profile.IsEnabled(),
		HasProxy:  strings.TrimSpace(profile.Proxy) != "",
		MaskedURL: MaskProxyURL(profile.Proxy),
		Notes:     profile.Notes,
	}
}

func publicAccountGroup(group AccountGroup) PublicAccountGroup {
	return PublicAccountGroup{
		ID:           group.ID,
		Enabled:      group.IsEnabled(),
		HasProxy:     strings.TrimSpace(group.Proxy) != "",
		MaskedProxy:  maskReference(group.Proxy),
		ProxyGroupID: group.ProxyGroupID,
	}
}

func normalizeGroup(group Group) (Group, error) {
	id := slugID(stripPrefix(group.ID, "group:"))
	if id == "" {
		id = slugID(group.Name)
	}
	if id == "" {
		return Group{}, ErrGroupIDRequired
	}
	name := strings.TrimSpace(group.Name)
	if name == "" {
		name = id
	}
	nodes := make([]Node, 0, len(group.Nodes))
	seen := map[string]int{}
	used := map[string]struct{}{}
	for index, node := range group.Nodes {
		normalized := normalizeNode(node, index)
		baseID := normalized.ID
		for {
			count := seen[baseID]
			if count > 0 {
				normalized.ID = baseID + "-" + itoa(count+1)
			} else {
				normalized.ID = baseID
			}
			seen[baseID] = count + 1
			if _, exists := used[normalized.ID]; !exists {
				used[normalized.ID] = struct{}{}
				break
			}
		}
		nodes = append(nodes, normalized)
	}
	_, flag, off := resolvedEnable(group.Enabled, group.Disabled)
	return Group{
		ID:                      id,
		Name:                    name,
		Enabled:                 flag,
		Disabled:                off,
		Strategy:                normalizeStrategy(group.Strategy),
		RotationIntervalMinutes: clampRotationMinutes(group.RotationIntervalMinutes),
		Notes:                   strings.TrimSpace(group.Notes),
		Nodes:                   nodes,
	}, nil
}

func normalizeNode(node Node, index int) Node {
	id := nodeID(node, index)
	name := strings.TrimSpace(node.Name)
	if name == "" {
		name = id
	}
	_, flag, off := resolvedEnable(node.Enabled, node.Disabled)
	limit, set := resolveImageConcurrency(node.ImageConcurrencyLimit, node.ImageConcurrencySet)
	return Node{
		ID:                    id,
		Name:                  name,
		URL:                   NormalizeProxyURL(strings.TrimSpace(node.URL)),
		Enabled:               flag,
		Disabled:              off,
		ImageConcurrencyLimit: limit,
		ImageConcurrencySet:   set,
		Notes:                 strings.TrimSpace(node.Notes),
		LastLatencyMS:         max(0, node.LastLatencyMS),
		FailCount:             max(0, node.FailCount),
		LastError:             strings.TrimSpace(node.LastError),
		LastCheckedAt:         node.LastCheckedAt,
		LastErrorAt:           node.LastErrorAt,
		CooldownUntil:         node.CooldownUntil,
	}
}

func normalizeNamedProfile(profile NamedProfile) (NamedProfile, error) {
	id := slugID(stripPrefix(profile.ID, "profile:"))
	if id == "" {
		id = slugID(profile.Name)
	}
	if id == "" {
		return NamedProfile{}, ErrProfileIDRequired
	}
	name := strings.TrimSpace(profile.Name)
	if name == "" {
		name = id
	}
	_, flag, off := resolvedEnable(profile.Enabled, profile.Disabled)
	return NamedProfile{
		ID:       id,
		Name:     name,
		Proxy:    NormalizeProxyURL(strings.TrimSpace(profile.Proxy)),
		NoProxy:  strings.TrimSpace(profile.NoProxy),
		Enabled:  flag,
		Disabled: off,
		Notes:    strings.TrimSpace(profile.Notes),
	}, nil
}

func normalizeRuntime(runtime RuntimeSettings) RuntimeSettings {
	out := runtime.Clone()
	out.EgressMode = out.normalizedEgressMode()
	out.ProxyURL = NormalizeProxyURL(strings.TrimSpace(out.ProxyURL))
	out.ResourceProxyURL = NormalizeProxyURL(strings.TrimSpace(out.ResourceProxyURL))
	out.Clearance = normalizeClearance(out.Clearance)
	out.ResetSessionStatusCodes = normalizeStatusCodes(out.ResetSessionStatusCodes)
	return out
}

func normalizeStatusCodes(codes []int) []int {
	if len(codes) == 0 {
		return []int{403}
	}
	out := make([]int, 0, len(codes))
	seen := map[int]struct{}{}
	for _, code := range codes {
		if code < 100 || code > 599 {
			continue
		}
		if _, ok := seen[code]; ok {
			continue
		}
		seen[code] = struct{}{}
		out = append(out, code)
	}
	if len(out) == 0 {
		return []int{403}
	}
	return out
}

func stripPrefix(value, prefix string) string {
	raw := strings.TrimSpace(value)
	if strings.HasPrefix(strings.ToLower(raw), prefix) {
		return raw[len(prefix):]
	}
	return raw
}

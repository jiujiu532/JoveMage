package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jiujiu532/jovemage/internal/storage"
	"gorm.io/gorm"
)

const (
	// SystemPolicyKeyIPAccessGlobal 是 jm_system_policies 中存储全局业务 IP/CIDR 黑白名单的策略键。
	SystemPolicyKeyIPAccessGlobal = "ip_access_global"
	// SystemPolicyKeyTrustedProxies 是 jm_system_policies 中存储可信反向代理列表的策略键。
	SystemPolicyKeyTrustedProxies = "trusted_proxies"
)

// IPListRule 描述单层（全局业务级或单把应用密钥级）IP/CIDR 黑白名单规则：
//   - Allow 为空表示该层不额外限制来源；非空时请求 IP 必须命中其中至少一项；
//   - Deny 命中任意一项即拒绝（黑名单优先于白名单）；
//   - 支持 IPv4、IPv6 与 CIDR 网段，存储前统一归一化（IPv4-mapped IPv6 转 IPv4，CIDR 主机位归零）。
type IPListRule struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

// IsEmpty 返回该层规则是否未配置任何白名单或黑名单条目。
func (r IPListRule) IsEmpty() bool {
	return len(r.Allow) == 0 && len(r.Deny) == 0
}

// IPAccessSnapshot 是单次请求使用的一致性双层访问控制策略快照（全局 + 单密钥）。
type IPAccessSnapshot struct {
	Global IPListRule `json:"global"`
	Key    IPListRule `json:"key"`
}

// IsEmpty 返回快照两层规则是否均为空。
func (s IPAccessSnapshot) IsEmpty() bool {
	return s.Global.IsEmpty() && s.Key.IsEmpty()
}

// parseIPOrCIDR 解析单个 IPv4/IPv6 地址或 CIDR 网段并归一化（与 httpapi.parseIPOrCIDR 语义严格一致）。
// 严格拒绝空条目、前后空白、非法 IP/CIDR 以及带 IPv6 %zone 的规则。
func parseIPOrCIDR(raw string) (prefix netip.Prefix, isCIDR bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return netip.Prefix{}, false, errors.New("empty IP/CIDR entry")
	}
	if trimmed != raw {
		return netip.Prefix{}, false, errors.New("IP/CIDR entry must not contain leading or trailing whitespace")
	}
	if strings.Contains(trimmed, "/") {
		p, parseErr := netip.ParsePrefix(trimmed)
		if parseErr != nil {
			return netip.Prefix{}, false, parseErr
		}
		addr := p.Addr()
		if addr.Zone() != "" {
			return netip.Prefix{}, false, errors.New("IPv6 zone is not allowed in CIDR rule")
		}
		if addr.Is4In6() {
			bits := p.Bits() - 96
			if bits < 0 || bits > 32 {
				return netip.Prefix{}, false, errors.New("invalid IPv4-mapped IPv6 CIDR prefix length")
			}
			return netip.PrefixFrom(addr.Unmap(), bits).Masked(), true, nil
		}
		return p.Masked(), true, nil
	}
	addr, parseErr := netip.ParseAddr(trimmed)
	if parseErr != nil {
		return netip.Prefix{}, false, parseErr
	}
	if addr.Zone() != "" {
		return netip.Prefix{}, false, errors.New("IPv6 zone is not allowed in IP rule")
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), false, nil
}

// normalizeIPOrCIDRString 严格解析单个 IP/CIDR 条目并返回规范化文本：
//   - 单 IP 返回归一化后的地址（如 ::ffff:203.0.113.5 -> 203.0.113.5）；
//   - CIDR 返回掩码归一化后的前缀（如 ::ffff:198.51.100.5/120 -> 198.51.100.0/24）。
func normalizeIPOrCIDRString(raw string) (string, error) {
	prefix, isCIDR, err := parseIPOrCIDR(raw)
	if err != nil {
		return "", err
	}
	if isCIDR {
		return prefix.String(), nil
	}
	return prefix.Addr().String(), nil
}

// NormalizeIPListEntries 严格校验并归一化一组 IP/CIDR 条目（去重、保持原有顺序，空列表返回非 nil 空切片）。
// 任一条目非法均返回 *KeyValidationError。
func NormalizeIPListEntries(entries []string) ([]string, error) {
	return normalizeIPListEntriesWithField("ip_list", entries)
}

func normalizeIPListEntriesWithField(field string, entries []string) ([]string, error) {
	if len(entries) == 0 {
		return []string{}, nil
	}
	out := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for idx, raw := range entries {
		norm, err := normalizeIPOrCIDRString(raw)
		if err != nil {
			return nil, &KeyValidationError{
				Message: fmt.Sprintf("%s 第 %d 项包含无效的 IP/CIDR 规则：%v", field, idx+1, err),
			}
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out, nil
}

// ValidateIPListEntries 严格校验一组 IP/CIDR 条目；非法时返回 *KeyValidationError。
func ValidateIPListEntries(entries []string) error {
	_, err := NormalizeIPListEntries(entries)
	return err
}

// NormalizeIPListRule 严格校验并归一化单层 IP/CIDR 黑白名单规则；非法时返回 *KeyValidationError。
func NormalizeIPListRule(rule IPListRule) (IPListRule, error) {
	allow, err := normalizeIPListEntriesWithField("ip_allow", rule.Allow)
	if err != nil {
		return IPListRule{}, err
	}
	deny, err := normalizeIPListEntriesWithField("ip_deny", rule.Deny)
	if err != nil {
		return IPListRule{}, err
	}
	return IPListRule{Allow: allow, Deny: deny}, nil
}

// ValidateIPListRule 严格校验单层 IP/CIDR 黑白名单规则；非法时返回 *KeyValidationError。
func ValidateIPListRule(rule IPListRule) error {
	_, err := NormalizeIPListRule(rule)
	return err
}

// normalizeIPListForDisplay 用于 PublicAPIKey 只读脱敏投影：将合法 IP/CIDR 归一化去重，始终返回非 nil 切片。
func normalizeIPListForDisplay(raw any) []string {
	var items []string
	switch typed := raw.(type) {
	case nil:
		return []string{}
	case []string:
		items = typed
	case []any:
		items = make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				items = append(items, text)
			}
		}
	default:
		return []string{}
	}
	if len(items) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, rawEntry := range items {
		norm, err := normalizeIPOrCIDRString(rawEntry)
		if err != nil {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out
}

func cloneStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneNonNilStringSlice(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// decodeStrictJSONArray 严格解析 JSON 字符串数组（拒绝 null、非数组、非字符串元素与尾随垃圾）。
func decodeStrictJSONArray(raw string, allowEmptyString bool) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if allowEmptyString {
			return []string{}, nil
		}
		return nil, errors.New("empty JSON array payload")
	}
	if trimmed[0] != '[' {
		return nil, errors.New("expected JSON array")
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	var items []string
	if err := dec.Decode(&items); err != nil {
		return nil, err
	}
	if err := ensureNoTrailingJSON(dec); err != nil {
		return nil, err
	}
	if items == nil {
		return nil, errors.New("unexpected null JSON array")
	}
	return items, nil
}

// decodeStrictIPListJSON 严格解析并校验持久化在 SQL 中的 IP/CIDR JSON 数组。
func decodeStrictIPListJSON(raw string, allowEmptyString bool, field string) ([]string, error) {
	items, err := decodeStrictJSONArray(raw, allowEmptyString)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", field, err)
	}
	return normalizeIPListEntriesWithField(field, items)
}

// decodeGlobalPolicyJSON 严格解析 jm_system_policies 中的全局 IP 黑白名单 JSON 对象。
func decodeGlobalPolicyJSON(raw string) (IPListRule, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return IPListRule{}, errors.New("global IP policy payload is empty")
	}
	if trimmed[0] != '{' {
		return IPListRule{}, errors.New("global IP policy payload must be a JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var payload struct {
		Allow []string `json:"allow"`
		Deny  []string `json:"deny"`
	}
	if err := dec.Decode(&payload); err != nil {
		return IPListRule{}, fmt.Errorf("decode global IP policy: %w", err)
	}
	if err := ensureNoTrailingJSON(dec); err != nil {
		return IPListRule{}, fmt.Errorf("global IP policy: %w", err)
	}
	return NormalizeIPListRule(IPListRule{
		Allow: payload.Allow,
		Deny:  payload.Deny,
	})
}

func ensureNoTrailingJSON(dec *json.Decoder) error {
	var extra any
	err := dec.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("unexpected trailing JSON content")
}

func encodeJSONText(v any) (storage.JSONText, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return storage.JSONText(strings.TrimRight(buf.String(), "\n")), nil
}

// SQLIPPolicyOptions 配置 SQLIPPolicyStore 的回调与依赖。
type SQLIPPolicyOptions struct {
	// OnTrustedProxiesChange 在可信代理保存或 Reload 发生变更时调用，用于原子刷新入站 ClientIPResolver。
	OnTrustedProxiesChange func([]string)
}

type policyCacheSnapshot struct {
	version        uint64
	global         IPListRule
	globalGen      uint64
	trustedProxies []string
	trustedGen     uint64
	keyRules       map[string]IPListRule
	loadErr        error
}

// SQLIPPolicyStore 基于 *storage.SQLStore 持久化全局 IP/CIDR 黑白名单、可信代理列表
// 与单密钥 IP/CIDR 策略，并通过原子不可变快照提供 10,000+ RPM 无锁 O(1) 一致性读取。
// 若数据库中任一持久化策略 JSON 或规则损坏，缓存将标记 loadErr 并 fail-closed 返回错误，绝不静默放行。
type SQLIPPolicyStore struct {
	store *storage.SQLStore

	writeMu      sync.Mutex
	cacheVersion atomic.Uint64
	cache        atomic.Pointer[policyCacheSnapshot]

	cbMu                   sync.Mutex
	onTrustedProxiesChange func([]string)
}

// NewSQLIPPolicyStore 构造基于 SQLStore 的双层 IP 策略与可信代理仓储，并立即预热一致性快照。
func NewSQLIPPolicyStore(store *storage.SQLStore, opts SQLIPPolicyOptions) *SQLIPPolicyStore {
	s := &SQLIPPolicyStore{
		store:                  store,
		onTrustedProxiesChange: opts.OnTrustedProxiesChange,
	}
	if store == nil {
		s.cache.Store(&policyCacheSnapshot{
			version: s.cacheVersion.Add(1),
			loadErr: errors.New("auth: nil sql store for ip policy"),
		})
		return s
	}
	_ = s.Reload(context.Background())
	return s
}

// SetOnTrustedProxiesChange 动态注册或替换可信代理变更回调（供组合根解耦装配顺序）。
func (s *SQLIPPolicyStore) SetOnTrustedProxiesChange(fn func([]string)) {
	if s == nil {
		return
	}
	s.cbMu.Lock()
	s.onTrustedProxiesChange = fn
	s.cbMu.Unlock()
}

// CacheVersion 返回当前原子策略快照的单调版本号。
func (s *SQLIPPolicyStore) CacheVersion() uint64 {
	if s == nil {
		return 0
	}
	snap := s.cache.Load()
	if snap == nil {
		return 0
	}
	return snap.version
}

// SnapshotForKey 以 O(1) 无锁方式读取指定应用密钥 ID 对应的双层一致性 IP 访问控制快照（Global + Key）。
// 若策略加载失败或库中规则损坏，严格 fail-closed 返回错误，绝不回落为空策略放行。
func (s *SQLIPPolicyStore) SnapshotForKey(ctx context.Context, keyID string) (IPAccessSnapshot, error) {
	if s == nil {
		return IPAccessSnapshot{}, errors.New("auth: nil ip policy store")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return IPAccessSnapshot{}, err
		}
	}
	snap := s.cache.Load()
	if snap == nil {
		if err := s.Reload(ctx); err != nil {
			return IPAccessSnapshot{}, err
		}
		snap = s.cache.Load()
	}
	if snap == nil {
		return IPAccessSnapshot{}, errors.New("auth: ip policy cache not initialized")
	}
	if snap.loadErr != nil {
		return IPAccessSnapshot{}, fmt.Errorf("auth: ip policy unavailable: %w", snap.loadErr)
	}
	keyRule := snap.keyRules[strings.TrimSpace(keyID)]
	return IPAccessSnapshot{
		Global: IPListRule{
			Allow: cloneStringSlice(snap.global.Allow),
			Deny:  cloneStringSlice(snap.global.Deny),
		},
		Key: IPListRule{
			Allow: cloneStringSlice(keyRule.Allow),
			Deny:  cloneStringSlice(keyRule.Deny),
		},
	}, nil
}

// CachedTrustedProxies 无锁读取当前原子快照中的可信代理列表；损坏时 fail-closed 返回错误。
func (s *SQLIPPolicyStore) CachedTrustedProxies() ([]string, error) {
	if s == nil {
		return nil, errors.New("auth: nil ip policy store")
	}
	snap := s.cache.Load()
	if snap == nil {
		return nil, errors.New("auth: ip policy cache not initialized")
	}
	if snap.loadErr != nil {
		return nil, fmt.Errorf("auth: trusted proxies unavailable: %w", snap.loadErr)
	}
	return cloneNonNilStringSlice(snap.trustedProxies), nil
}

// GetGlobalPolicy 从数据库读取并校验全局业务 IP/CIDR 黑白名单及当前持久化版本。
// 未配置时返回空规则与 generation=0；若库中数据损坏则 fail-closed 返回错误。
func (s *SQLIPPolicyStore) GetGlobalPolicy(ctx context.Context) (IPListRule, uint64, error) {
	if s == nil || s.store == nil {
		return IPListRule{}, 0, errors.New("auth: nil sql ip policy store")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return IPListRule{}, 0, err
	}
	var (
		rule IPListRule
		gen  uint64
	)
	err := s.store.WithTx(ctx, func(tx *gorm.DB) error {
		var row storage.SystemPolicyRow
		findErr := tx.Where("policy_key = ?", SystemPolicyKeyIPAccessGlobal).First(&row).Error
		if errors.Is(findErr, gorm.ErrRecordNotFound) {
			rule = IPListRule{Allow: []string{}, Deny: []string{}}
			gen = 0
			return nil
		}
		if findErr != nil {
			return findErr
		}
		decoded, decErr := decodeGlobalPolicyJSON(string(row.PayloadJSON))
		if decErr != nil {
			return decErr
		}
		rule = decoded
		gen = row.Version
		return nil
	})
	if err != nil {
		return IPListRule{}, 0, err
	}
	return rule, gen, nil
}

// SaveGlobalPolicy 先校验并归一化全局 IP/CIDR 黑白名单，校验失败返回 *KeyValidationError 且绝不修改原有策略；
// 校验通过后按 expectedGen 乐观 CAS 写库，并在同一事务快照下原子发布新缓存。
func (s *SQLIPPolicyStore) SaveGlobalPolicy(ctx context.Context, rule IPListRule, expectedGen *uint64) (IPListRule, uint64, error) {
	if s == nil || s.store == nil {
		return IPListRule{}, 0, errors.New("auth: nil sql ip policy store")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return IPListRule{}, 0, err
	}
	normalized, err := NormalizeIPListRule(rule)
	if err != nil {
		return IPListRule{}, 0, err
	}
	payloadJSON, err := encodeJSONText(normalized)
	if err != nil {
		return IPListRule{}, 0, fmt.Errorf("auth: encode global IP policy: %w", err)
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if err := ctx.Err(); err != nil {
		return IPListRule{}, 0, err
	}
	var (
		nextGen  uint64
		nextSnap *policyCacheSnapshot
	)
	err = s.store.WithTx(ctx, func(tx *gorm.DB) error {
		savedGen, saveErr := upsertSystemPolicyTx(tx, SystemPolicyKeyIPAccessGlobal, payloadJSON, expectedGen)
		if saveErr != nil {
			return saveErr
		}
		if auditErr := storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "ip_policy",
			TargetID:    "global",
			TargetLabel: "全站访问控制策略",
			ScopeKind:   "global",
			Diff: map[string]any{
				"ip_allow": cloneNonNilStringSlice(normalized.Allow),
				"ip_deny":  cloneNonNilStringSlice(normalized.Deny),
			},
			Summary: "更新全站 IP 访问控制黑白名单",
		}); auditErr != nil {
			return auditErr
		}
		nextGen = savedGen
		nextSnap = s.buildSnapshotTx(tx)
		return nil
	})
	if err != nil {
		return IPListRule{}, 0, err
	}
	nextSnap.version = s.cacheVersion.Add(1)
	s.cache.Store(nextSnap)
	return IPListRule{
		Allow: cloneNonNilStringSlice(normalized.Allow),
		Deny:  cloneNonNilStringSlice(normalized.Deny),
	}, nextGen, nil
}

// GetTrustedProxies 从数据库读取并校验可信反向代理列表及当前持久化版本。
// 未配置时返回空切片与 generation=0；若库中数据损坏则 fail-closed 返回错误。
func (s *SQLIPPolicyStore) GetTrustedProxies(ctx context.Context) ([]string, uint64, error) {
	if s == nil || s.store == nil {
		return nil, 0, errors.New("auth: nil sql ip policy store")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	var (
		proxies []string
		gen     uint64
	)
	err := s.store.WithTx(ctx, func(tx *gorm.DB) error {
		var row storage.SystemPolicyRow
		findErr := tx.Where("policy_key = ?", SystemPolicyKeyTrustedProxies).First(&row).Error
		if errors.Is(findErr, gorm.ErrRecordNotFound) {
			proxies = []string{}
			gen = 0
			return nil
		}
		if findErr != nil {
			return findErr
		}
		decoded, decErr := decodeStrictIPListJSON(string(row.PayloadJSON), false, SystemPolicyKeyTrustedProxies)
		if decErr != nil {
			return decErr
		}
		proxies = decoded
		gen = row.Version
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return proxies, gen, nil
}

// SaveTrustedProxies 先严格校验可信代理列表（任一条目非法返回 *KeyValidationError 且保留原策略），
// 通过后按 expectedGen 乐观 CAS 写库、原子发布新缓存，并通知 onTrustedProxiesChange 回调。
func (s *SQLIPPolicyStore) SaveTrustedProxies(ctx context.Context, proxies []string, expectedGen *uint64) ([]string, uint64, error) {
	if s == nil || s.store == nil {
		return nil, 0, errors.New("auth: nil sql ip policy store")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	normalized, err := normalizeIPListEntriesWithField(SystemPolicyKeyTrustedProxies, proxies)
	if err != nil {
		return nil, 0, err
	}
	payloadJSON, err := encodeJSONText(normalized)
	if err != nil {
		return nil, 0, fmt.Errorf("auth: encode trusted proxies: %w", err)
	}

	nextGen, saveErr := func() (uint64, error) {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()

		if err := ctx.Err(); err != nil {
			return 0, err
		}
		var (
			savedGen uint64
			nextSnap *policyCacheSnapshot
		)
		txErr := s.store.WithTx(ctx, func(tx *gorm.DB) error {
			g, err := upsertSystemPolicyTx(tx, SystemPolicyKeyTrustedProxies, payloadJSON, expectedGen)
			if err != nil {
				return err
			}
			if auditErr := storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
				TargetType:  "ip_policy",
				TargetID:    "global",
				TargetLabel: "全站访问控制策略",
				ScopeKind:   "global",
				Diff: map[string]any{
					"trusted_proxies": cloneNonNilStringSlice(normalized),
				},
				Summary: "更新可信反向代理列表",
			}); auditErr != nil {
				return auditErr
			}
			savedGen = g
			nextSnap = s.buildSnapshotTx(tx)
			return nil
		})
		if txErr != nil {
			return 0, txErr
		}
		nextSnap.version = s.cacheVersion.Add(1)
		s.cache.Store(nextSnap)
		return savedGen, nil
	}()
	if saveErr != nil {
		return nil, 0, saveErr
	}

	s.notifyTrustedProxiesLatest()
	return cloneNonNilStringSlice(normalized), nextGen, nil
}

// PolicyBatchUpdate 描述一次原子批量保存全局业务 IP 黑白名单与可信代理列表的请求。
//   - 仅当 HasGlobalAllow && HasGlobalDeny 均为 true 时执行全局策略全量覆盖（不解码旧行，可直接修复损坏的 JSON 行）；
//   - 仅设置 HasGlobalAllow 或 HasGlobalDeny 之一时，读取并解码现有全局策略行以保留未修改的另一半；
//   - 当 HasTrustedProxies 为 true 时直接覆盖 trusted_proxies（不解码旧行，可直接修复损坏的 JSON 行）；
//   - 所有提供的条目在触碰数据库前完成严格校验，任一条目非法即返回 *KeyValidationError 且零变更。
type PolicyBatchUpdate struct {
	HasGlobalAllow    bool
	GlobalAllow       []string
	HasGlobalDeny     bool
	GlobalDeny        []string
	HasTrustedProxies bool
	TrustedProxies    []string
	ExpectedGlobalGen *uint64
	ExpectedProxyGen  *uint64
}

// PolicyBatchResult 返回 SavePolicies 原子提交后的全局规则、可信代理列表及各自持久化版本。
type PolicyBatchResult struct {
	GlobalRule     IPListRule
	GlobalGen      uint64
	TrustedProxies []string
	ProxyGen       uint64
}

// SavePolicies 在单一 SQLStore.WithTx 短事务中原子保存全局业务 IP 黑白名单与/或可信代理列表，
// 避免多步写入导致部分提交（例如可信代理版本冲突时全局规则一并回滚）。
func (s *SQLIPPolicyStore) SavePolicies(ctx context.Context, req PolicyBatchUpdate) (PolicyBatchResult, error) {
	if s == nil || s.store == nil {
		return PolicyBatchResult{}, errors.New("auth: nil sql ip policy store")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return PolicyBatchResult{}, err
	}

	// 在触碰数据库前完成全部待写条目的严格校验与归一化，任一项非法即返回 *KeyValidationError 且零副作用。
	var (
		normAllow   []string
		normDeny    []string
		normProxies []string
		err         error
	)
	if req.HasGlobalAllow {
		normAllow, err = normalizeIPListEntriesWithField("ip_allow", req.GlobalAllow)
		if err != nil {
			return PolicyBatchResult{}, err
		}
	}
	if req.HasGlobalDeny {
		normDeny, err = normalizeIPListEntriesWithField("ip_deny", req.GlobalDeny)
		if err != nil {
			return PolicyBatchResult{}, err
		}
	}
	if req.HasTrustedProxies {
		normProxies, err = normalizeIPListEntriesWithField(SystemPolicyKeyTrustedProxies, req.TrustedProxies)
		if err != nil {
			return PolicyBatchResult{}, err
		}
	}

	updateGlobal := req.HasGlobalAllow || req.HasGlobalDeny
	fullGlobalReplace := req.HasGlobalAllow && req.HasGlobalDeny
	anyWrite := updateGlobal || req.HasTrustedProxies

	res, saveErr := func() (PolicyBatchResult, error) {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()

		if err := ctx.Err(); err != nil {
			return PolicyBatchResult{}, err
		}

		var (
			out      PolicyBatchResult
			nextSnap *policyCacheSnapshot
		)
		txErr := s.store.WithTx(ctx, func(tx *gorm.DB) error {
			// 1. 全局业务 IP 黑白名单（ip_access_global）
			switch {
			case fullGlobalReplace:
				finalGlobal := IPListRule{
					Allow: cloneNonNilStringSlice(normAllow),
					Deny:  cloneNonNilStringSlice(normDeny),
				}
				payloadJSON, encErr := encodeJSONText(finalGlobal)
				if encErr != nil {
					return fmt.Errorf("auth: encode global IP policy: %w", encErr)
				}
				// 全量替换不解码旧 JSON，允许在旧行损坏时直接修复覆盖，同时仍严格校验 ExpectedGlobalGen。
				savedGen, upsertErr := upsertSystemPolicyTx(tx, SystemPolicyKeyIPAccessGlobal, payloadJSON, req.ExpectedGlobalGen)
				if upsertErr != nil {
					return upsertErr
				}
				out.GlobalRule = finalGlobal
				out.GlobalGen = savedGen

			case updateGlobal:
				var existing storage.SystemPolicyRow
				findErr := tx.Where("policy_key = ?", SystemPolicyKeyIPAccessGlobal).First(&existing).Error
				curRule := IPListRule{Allow: []string{}, Deny: []string{}}
				if errors.Is(findErr, gorm.ErrRecordNotFound) {
					if req.ExpectedGlobalGen != nil && *req.ExpectedGlobalGen != 0 {
						return &GenerationConflictError{
							Domain:   SystemPolicyKeyIPAccessGlobal,
							Expected: *req.ExpectedGlobalGen,
							Current:  0,
						}
					}
				} else if findErr != nil {
					return findErr
				} else {
					if req.ExpectedGlobalGen != nil && *req.ExpectedGlobalGen != existing.Version {
						return &GenerationConflictError{
							Domain:   SystemPolicyKeyIPAccessGlobal,
							Expected: *req.ExpectedGlobalGen,
							Current:  existing.Version,
						}
					}
					decoded, decErr := decodeGlobalPolicyJSON(string(existing.PayloadJSON))
					if decErr != nil {
						return decErr
					}
					curRule = decoded
				}
				finalGlobal := IPListRule{
					Allow: cloneNonNilStringSlice(curRule.Allow),
					Deny:  cloneNonNilStringSlice(curRule.Deny),
				}
				if req.HasGlobalAllow {
					finalGlobal.Allow = cloneNonNilStringSlice(normAllow)
				}
				if req.HasGlobalDeny {
					finalGlobal.Deny = cloneNonNilStringSlice(normDeny)
				}
				payloadJSON, encErr := encodeJSONText(finalGlobal)
				if encErr != nil {
					return fmt.Errorf("auth: encode global IP policy: %w", encErr)
				}
				savedGen, upsertErr := upsertSystemPolicyTx(tx, SystemPolicyKeyIPAccessGlobal, payloadJSON, req.ExpectedGlobalGen)
				if upsertErr != nil {
					return upsertErr
				}
				out.GlobalRule = finalGlobal
				out.GlobalGen = savedGen

			default:
				var existing storage.SystemPolicyRow
				findErr := tx.Where("policy_key = ?", SystemPolicyKeyIPAccessGlobal).First(&existing).Error
				if errors.Is(findErr, gorm.ErrRecordNotFound) {
					if req.ExpectedGlobalGen != nil && *req.ExpectedGlobalGen != 0 {
						return &GenerationConflictError{
							Domain:   SystemPolicyKeyIPAccessGlobal,
							Expected: *req.ExpectedGlobalGen,
							Current:  0,
						}
					}
					out.GlobalRule = IPListRule{Allow: []string{}, Deny: []string{}}
					out.GlobalGen = 0
				} else if findErr != nil {
					return findErr
				} else {
					if req.ExpectedGlobalGen != nil && *req.ExpectedGlobalGen != existing.Version {
						return &GenerationConflictError{
							Domain:   SystemPolicyKeyIPAccessGlobal,
							Expected: *req.ExpectedGlobalGen,
							Current:  existing.Version,
						}
					}
					out.GlobalGen = existing.Version
					if decoded, decErr := decodeGlobalPolicyJSON(string(existing.PayloadJSON)); decErr == nil {
						out.GlobalRule = decoded
					} else if !anyWrite {
						return decErr
					} else {
						out.GlobalRule = IPListRule{Allow: []string{}, Deny: []string{}}
					}
				}
			}

			// 2. 可信反向代理列表（trusted_proxies）
			if req.HasTrustedProxies {
				finalProxies := cloneNonNilStringSlice(normProxies)
				payloadJSON, encErr := encodeJSONText(finalProxies)
				if encErr != nil {
					return fmt.Errorf("auth: encode trusted proxies: %w", encErr)
				}
				// 全量替换不解码旧 JSON，允许直接修复损坏的 trusted_proxies 行，同时严格校验 ExpectedProxyGen。
				savedGen, upsertErr := upsertSystemPolicyTx(tx, SystemPolicyKeyTrustedProxies, payloadJSON, req.ExpectedProxyGen)
				if upsertErr != nil {
					return upsertErr
				}
				out.TrustedProxies = finalProxies
				out.ProxyGen = savedGen
			} else {
				var existing storage.SystemPolicyRow
				findErr := tx.Where("policy_key = ?", SystemPolicyKeyTrustedProxies).First(&existing).Error
				if errors.Is(findErr, gorm.ErrRecordNotFound) {
					if req.ExpectedProxyGen != nil && *req.ExpectedProxyGen != 0 {
						return &GenerationConflictError{
							Domain:   SystemPolicyKeyTrustedProxies,
							Expected: *req.ExpectedProxyGen,
							Current:  0,
						}
					}
					out.TrustedProxies = []string{}
					out.ProxyGen = 0
				} else if findErr != nil {
					return findErr
				} else {
					if req.ExpectedProxyGen != nil && *req.ExpectedProxyGen != existing.Version {
						return &GenerationConflictError{
							Domain:   SystemPolicyKeyTrustedProxies,
							Expected: *req.ExpectedProxyGen,
							Current:  existing.Version,
						}
					}
					out.ProxyGen = existing.Version
					if decoded, decErr := decodeStrictIPListJSON(string(existing.PayloadJSON), false, SystemPolicyKeyTrustedProxies); decErr == nil {
						out.TrustedProxies = decoded
					} else if !anyWrite {
						return decErr
					} else {
						out.TrustedProxies = []string{}
					}
				}
			}

			if anyWrite {
				auditDiff := map[string]any{}
				if req.HasGlobalAllow {
					auditDiff["ip_allow"] = cloneNonNilStringSlice(out.GlobalRule.Allow)
				}
				if req.HasGlobalDeny {
					auditDiff["ip_deny"] = cloneNonNilStringSlice(out.GlobalRule.Deny)
				}
				if req.HasTrustedProxies {
					auditDiff["trusted_proxies"] = cloneNonNilStringSlice(out.TrustedProxies)
				}
				if auditErr := storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
					TargetType:  "ip_policy",
					TargetID:    "global",
					TargetLabel: "全站访问控制策略",
					ScopeKind:   "global",
					Diff:        auditDiff,
					Summary:     "更新全站访问控制与可信代理策略",
				}); auditErr != nil {
					return auditErr
				}
				nextSnap = s.buildSnapshotTx(tx)
			}
			return nil
		})
		if txErr != nil {
			return PolicyBatchResult{}, txErr
		}
		if anyWrite && nextSnap != nil {
			nextSnap.version = s.cacheVersion.Add(1)
			s.cache.Store(nextSnap)
		}
		return PolicyBatchResult{
			GlobalRule: IPListRule{
				Allow: cloneNonNilStringSlice(out.GlobalRule.Allow),
				Deny:  cloneNonNilStringSlice(out.GlobalRule.Deny),
			},
			GlobalGen:      out.GlobalGen,
			TrustedProxies: cloneNonNilStringSlice(out.TrustedProxies),
			ProxyGen:       out.ProxyGen,
		}, nil
	}()
	if saveErr != nil {
		return PolicyBatchResult{}, saveErr
	}
	if req.HasTrustedProxies {
		s.notifyTrustedProxiesLatest()
	}
	return res, nil
}

// Reload 在单个一致数据库事务中重新加载全局黑白名单、可信代理与全部单密钥 IP 策略并原子替换快照。
// 若查询失败或任一持久化策略损坏，写入 fail-closed 快照（loadErr != nil）并返回错误。
func (s *SQLIPPolicyStore) Reload(ctx context.Context) error {
	if s == nil || s.store == nil {
		return errors.New("auth: nil sql ip policy store")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	shouldNotify, reloadErr := func() (bool, error) {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()

		prev := s.cache.Load()
		var nextSnap *policyCacheSnapshot
		txErr := s.store.WithTx(ctx, func(tx *gorm.DB) error {
			nextSnap = s.buildSnapshotTx(tx)
			return nil
		})
		if txErr != nil {
			failed := &policyCacheSnapshot{
				version: s.cacheVersion.Add(1),
				loadErr: txErr,
			}
			s.cache.Store(failed)
			return false, txErr
		}
		nextSnap.version = s.cacheVersion.Add(1)
		s.cache.Store(nextSnap)
		if nextSnap.loadErr != nil {
			return false, nextSnap.loadErr
		}
		changed := prev == nil || prev.loadErr != nil || !stringSlicesEqual(prev.trustedProxies, nextSnap.trustedProxies)
		return changed, nil
	}()
	if reloadErr != nil {
		return reloadErr
	}
	if shouldNotify {
		s.notifyTrustedProxiesLatest()
	}
	return nil
}

func (s *SQLIPPolicyStore) notifyTrustedProxiesLatest() {
	s.cbMu.Lock()
	defer s.cbMu.Unlock()
	if s.onTrustedProxiesChange == nil {
		return
	}
	snap := s.cache.Load()
	if snap == nil || snap.loadErr != nil {
		return
	}
	s.onTrustedProxiesChange(cloneNonNilStringSlice(snap.trustedProxies))
}

// buildSnapshotTx 在调用方持有的事务中读取全局策略、可信代理与所有密钥 IP 规则，构造完整一致快照。
// 若任一行读取或解析/校验失败，返回带 loadErr 的 fail-closed 快照，绝不回退为空白名单放行。
func (s *SQLIPPolicyStore) buildSnapshotTx(tx *gorm.DB) *policyCacheSnapshot {
	snap := &policyCacheSnapshot{
		global:         IPListRule{Allow: []string{}, Deny: []string{}},
		trustedProxies: []string{},
		keyRules:       map[string]IPListRule{},
	}

	var policyRows []storage.SystemPolicyRow
	if err := tx.Where("policy_key IN ?", []string{SystemPolicyKeyIPAccessGlobal, SystemPolicyKeyTrustedProxies}).
		Find(&policyRows).Error; err != nil {
		snap.loadErr = fmt.Errorf("query system policies: %w", err)
		return snap
	}
	for _, row := range policyRows {
		switch row.PolicyKey {
		case SystemPolicyKeyIPAccessGlobal:
			decoded, err := decodeGlobalPolicyJSON(string(row.PayloadJSON))
			if err != nil {
				snap.loadErr = fmt.Errorf("corrupt %s policy: %w", SystemPolicyKeyIPAccessGlobal, err)
				return snap
			}
			snap.global = decoded
			snap.globalGen = row.Version
		case SystemPolicyKeyTrustedProxies:
			decoded, err := decodeStrictIPListJSON(string(row.PayloadJSON), false, SystemPolicyKeyTrustedProxies)
			if err != nil {
				snap.loadErr = fmt.Errorf("corrupt %s policy: %w", SystemPolicyKeyTrustedProxies, err)
				return snap
			}
			snap.trustedProxies = decoded
			snap.trustedGen = row.Version
		}
	}

	var keyRows []struct {
		KeyID       string           `gorm:"column:key_id"`
		IPAllowJSON storage.JSONText `gorm:"column:ip_allow_json"`
		IPDenyJSON  storage.JSONText `gorm:"column:ip_deny_json"`
	}
	if err := tx.Table(storage.TableAuthKeys).
		Select("key_id", "ip_allow_json", "ip_deny_json").
		Order("seq_id ASC").
		Find(&keyRows).Error; err != nil {
		snap.loadErr = fmt.Errorf("query auth key ip policies: %w", err)
		return snap
	}
	for _, row := range keyRows {
		allow, err := decodeStrictIPListJSON(string(row.IPAllowJSON), true, "ip_allow")
		if err != nil {
			snap.loadErr = fmt.Errorf("corrupt ip_allow for key %s: %w", row.KeyID, err)
			return snap
		}
		deny, err := decodeStrictIPListJSON(string(row.IPDenyJSON), true, "ip_deny")
		if err != nil {
			snap.loadErr = fmt.Errorf("corrupt ip_deny for key %s: %w", row.KeyID, err)
			return snap
		}
		if len(allow) > 0 || len(deny) > 0 {
			snap.keyRules[strings.TrimSpace(row.KeyID)] = IPListRule{
				Allow: allow,
				Deny:  deny,
			}
		}
	}
	return snap
}

func upsertSystemPolicyTx(tx *gorm.DB, policyKey string, payload storage.JSONText, expectedGen *uint64) (uint64, error) {
	nowMs := time.Now().UTC().UnixMilli()
	var existing storage.SystemPolicyRow
	findErr := tx.Where("policy_key = ?", policyKey).First(&existing).Error
	if errors.Is(findErr, gorm.ErrRecordNotFound) {
		if expectedGen != nil && *expectedGen != 0 {
			return 0, &GenerationConflictError{
				Domain:   policyKey,
				Expected: *expectedGen,
				Current:  0,
			}
		}
		row := storage.SystemPolicyRow{
			PolicyKey:   policyKey,
			PayloadJSON: payload,
			Version:     1,
			UpdatedAtMs: nowMs,
		}
		if createErr := tx.Create(&row).Error; createErr != nil {
			return 0, createErr
		}
		return 1, nil
	}
	if findErr != nil {
		return 0, findErr
	}
	if expectedGen != nil && *expectedGen != existing.Version {
		return 0, &GenerationConflictError{
			Domain:   policyKey,
			Expected: *expectedGen,
			Current:  existing.Version,
		}
	}
	nextGen := existing.Version + 1
	res := tx.Model(&storage.SystemPolicyRow{}).
		Where("policy_key = ? AND version = ?", policyKey, existing.Version).
		Updates(map[string]any{
			"payload_json":  payload,
			"version":       nextGen,
			"updated_at_ms": nowMs,
		})
	if res.Error != nil {
		return 0, res.Error
	}
	if res.RowsAffected != 1 {
		return 0, &GenerationConflictError{
			Domain:   policyKey,
			Expected: existing.Version,
			Current:  existing.Version,
		}
	}
	return nextGen, nil
}

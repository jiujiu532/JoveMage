package accounts

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// Repository 是内存账号快照源。实现不得写入 data/。
type Repository interface {
	List() []AccountSnapshot
	Get(id string) (AccountSnapshot, bool)
	// GetByStrictID 仅按稳定不透明账号 ID 精确查找，绝不回落匹配 AccessToken/session_token 等明文凭据。
	GetByStrictID(id string) (AccountSnapshot, bool)
	Put(account AccountSnapshot)
	// Remove 按 identity 删除一条快照；不存在时为无操作。
	Remove(id string)
	Apply(id string, fn func(AccountSnapshot) AccountSnapshot) (AccountSnapshot, bool)
}

type MemoryRepository struct {
	mu       sync.Mutex
	accounts map[string]AccountSnapshot
	order    []string
}

func NewMemoryRepository(accounts ...AccountSnapshot) *MemoryRepository {
	repo := &MemoryRepository{accounts: map[string]AccountSnapshot{}}
	for _, account := range accounts {
		repo.Put(account)
	}
	return repo
}

func (r *MemoryRepository) List() []AccountSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]AccountSnapshot, 0, len(r.order))
	for _, id := range r.order {
		account, ok := r.accounts[id]
		if !ok {
			continue
		}
		out = append(out, account.clone())
	}
	return out
}

func (r *MemoryRepository) Get(id string) (AccountSnapshot, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	account, ok := r.lookupLocked(id)
	if !ok {
		return AccountSnapshot{}, false
	}
	return account.clone(), true
}

// GetByStrictID 仅按稳定不透明账号 ID 精确查找，绝不回落匹配明文 access_token/session_token/refresh_token/cookie。
func (r *MemoryRepository) GetByStrictID(id string) (AccountSnapshot, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	account, ok := r.lookupStrictIDLocked(id)
	if !ok {
		return AccountSnapshot{}, false
	}
	return account.clone(), true
}

func (r *MemoryRepository) Remove(id string) {
	if strings.TrimSpace(id) == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key, ok := r.lookupKeyLocked(id)
	if !ok {
		return
	}
	delete(r.accounts, key)
	for i, existing := range r.order {
		if existing == key {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
}

func (r *MemoryRepository) lookupKeyLocked(id string) (string, bool) {
	account, ok := r.lookupLocked(id)
	if !ok {
		return "", false
	}
	return account.Identity(), true
}

func (r *MemoryRepository) Put(account AccountSnapshot) {
	if strings.TrimSpace(account.AccessToken) == "" &&
		strings.TrimSpace(account.ID) == "" &&
		rawSessionToken(account.Fields) == "" &&
		!nonEmptyCredentialValue(rawCookie(account.Fields)) {
		return
	}
	source, channelID, ok := ResolveAccountSourceAndChannel(account.SourceType, account.ChannelID)
	if !ok {
		return
	}
	account.SourceType = source
	account.ChannelID = channelID

	r.mu.Lock()
	defer r.mu.Unlock()
	r.putLocked(normalizeAccount(account))
}

func (r *MemoryRepository) Apply(id string, fn func(AccountSnapshot) AccountSnapshot) (AccountSnapshot, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	current, ok := r.lookupLocked(id)
	if !ok {
		return AccountSnapshot{}, false
	}
	next := normalizeAccount(fn(current.clone()))
	if next.Identity() == "" {
		return AccountSnapshot{}, false
	}
	if next.Identity() != current.Identity() {
		delete(r.accounts, current.Identity())
		for i, existing := range r.order {
			if existing == current.Identity() {
				r.order = append(r.order[:i], r.order[i+1:]...)
				break
			}
		}
	}
	r.putLocked(next)
	return next.clone(), true
}

func (r *MemoryRepository) lookupLocked(id string) (AccountSnapshot, bool) {
	key := strings.TrimSpace(id)
	if key == "" {
		return AccountSnapshot{}, false
	}
	if account, ok := r.accounts[key]; ok {
		return account, true
	}
	// 精确字段匹配优先，按注册顺序保证确定性。
	for _, mapKey := range r.order {
		account, ok := r.accounts[mapKey]
		if !ok {
			continue
		}
		if account.AccessToken == key || account.ID == key || rawSessionToken(account.Fields) == key {
			return account, true
		}
	}
	// 不透明哈希 ID 兜底防线：兼容管理端或外部使用派生 token:<10hex> 定位带显式 id/account_id 的账号。
	if strings.HasPrefix(key, "token:") {
		for _, mapKey := range r.order {
			account, ok := r.accounts[mapKey]
			if !ok {
				continue
			}
			if account.AccessToken != "" && opaqueAccountID(account.AccessToken) == key {
				return account, true
			}
			if sess := rawSessionToken(account.Fields); sess != "" && opaqueAccountID(sess) == key {
				return account, true
			}
			if ck := rawCookie(account.Fields); ck != nil && nonEmptyCredentialValue(ck) && opaqueCookieID(ck) == key {
				return account, true
			}
		}
	}
	return AccountSnapshot{}, false
}

func (r *MemoryRepository) lookupStrictIDLocked(id string) (AccountSnapshot, bool) {
	key := strings.TrimSpace(id)
	if key == "" || looksLikeCredentialID(key) {
		return AccountSnapshot{}, false
	}
	if account, ok := r.accounts[key]; ok {
		if !snapshotMatchesRawCredential(account, key) {
			return account, true
		}
		return AccountSnapshot{}, false
	}
	for _, mapKey := range r.order {
		account, ok := r.accounts[mapKey]
		if !ok {
			continue
		}
		if snapshotMatchesRawCredential(account, key) {
			continue
		}
		if strings.TrimSpace(account.ID) == key || account.Identity() == key {
			return account, true
		}
		if account.Fields != nil && StableOpaqueAccountID(account.Fields, nil) == key {
			return account, true
		}
	}
	return AccountSnapshot{}, false
}

func snapshotMatchesRawCredential(account AccountSnapshot, candidate string) bool {
	want := strings.TrimSpace(candidate)
	if want == "" {
		return false
	}
	if tok := strings.TrimSpace(account.AccessToken); tok != "" && tok == want {
		return true
	}
	return matchesAnyRawCredential(account.Fields, want)
}

func (r *MemoryRepository) putLocked(account AccountSnapshot) {
	id := account.Identity()
	if id == "" {
		return
	}
	if _, exists := r.accounts[id]; !exists {
		r.order = append(r.order, id)
	}
	r.accounts[id] = account.clone()
}

func normalizeAccount(account AccountSnapshot) AccountSnapshot {
	account.AccessToken = strings.TrimSpace(account.AccessToken)
	account.ID = strings.TrimSpace(account.ID)
	sessionTok := rawSessionToken(account.Fields)
	if account.ID == "" {
		switch {
		case account.AccessToken != "":
			account.ID = opaqueAccountID(account.AccessToken)
		case sessionTok != "":
			account.ID = opaqueAccountID(sessionTok)
		case nonEmptyCredentialValue(rawCookie(account.Fields)):
			account.ID = opaqueCookieID(rawCookie(account.Fields))
		}
	}
	source, channelID, ok := ResolveAccountSourceAndChannel(account.SourceType, account.ChannelID)
	if ok {
		account.SourceType = source
		account.ChannelID = channelID
	} else {
		account.SourceType = NormalizeSourceType(account.SourceType)
		account.ChannelID = ChannelIDOf(account.SourceType, account.ChannelID)
	}
	account.Status = NormalizeStatus(account.Status)
	if account.Status == "" {
		account.Status = StatusNormal
	}
	if account.Quota < 0 {
		account.Quota = 0
	}
	if account.DailyImageCount < 0 {
		account.DailyImageCount = 0
	}
	if ChannelIDOf(account.SourceType, account.ChannelID) == "chatgpt" {
		tok := account.AccessToken
		if tok == "" && account.Fields != nil {
			tok = strings.TrimSpace(asString(account.Fields["access_token"]))
		}
		explicitLine := strings.ToLower(strings.TrimSpace(mapString(account.Fields, "line")))
		hasExplicitLine := explicitLine == "web" || explicitLine == "codex"
		isCodex, clientID, claims, hasClaims := resolveCodexMetadata(tok, account.SourceType, account.ChannelID, account.Fields)
		if hasExplicitLine || (hasClaims && claims.ClientID != "") {
			account.IsCodex = isCodex
		} else {
			account.IsCodex = account.IsCodex || isCodex
		}
		if account.PlanType == "" && hasClaims && claims.PlanType != "" {
			account.PlanType = claims.PlanType
		}
		if clientID != "" || account.IsCodex || hasExplicitLine || (hasClaims && claims.ChatGPTAccountID != "") {
			if account.Fields == nil {
				account.Fields = map[string]any{}
			}
			account.Fields["is_codex"] = account.IsCodex
			if clientID != "" {
				account.Fields["client_id"] = clientID
			}
			if hasClaims && claims.ChatGPTAccountID != "" && strings.TrimSpace(asString(account.Fields["chatgpt_account_id"])) == "" {
				account.Fields["chatgpt_account_id"] = claims.ChatGPTAccountID
			}
		}
	}
	if !account.LastRemoteChecked.IsZero() {
		account.LastRemoteChecked = account.LastRemoteChecked.UTC()
	}
	return account
}

func AccountsFromRaw(items []map[string]any) []AccountSnapshot {
	out := make([]AccountSnapshot, 0, len(items))
	for _, item := range items {
		snapshot, ok := SnapshotFromRaw(item)
		if !ok {
			continue
		}
		out = append(out, snapshot)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Identity() < out[j].Identity()
	})
	return out
}

func ClockNow(now func() time.Time) time.Time {
	if now == nil {
		return time.Now().UTC()
	}
	return now().UTC()
}

// NewPoolFromRaw 从只读存储快照构造内存号池，不写 data/。
func NewPoolFromRaw(items []map[string]any, cfg PoolConfig) *Pool {
	return NewPool(NewMemoryRepository(AccountsFromRaw(items)...), cfg)
}

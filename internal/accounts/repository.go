package accounts

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// Repository 是 Slice 2 的内存账号快照源。实现不得写入 data/ 或 Python StorageBackend。
type Repository interface {
	List() []AccountSnapshot
	Get(id string) (AccountSnapshot, bool)
	Put(account AccountSnapshot)
	// Remove 按 identity 删除一条快照；不存在时为无操作。供 Phase C3b 的原地
	// generation-aware Reconcile 在账号从 durable 存储删除且无 in-flight 时清理。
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

// Remove 按 identity 删除一条快照；不存在时为无操作。供 Pool.Reconcile 清理已从
// durable 存储删除的账号。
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
	key := strings.TrimSpace(id)
	if _, ok := r.accounts[key]; ok {
		return key, true
	}
	for _, account := range r.accounts {
		if account.AccessToken == key || account.ID == key {
			return account.Identity(), true
		}
	}
	return "", false
}

func (r *MemoryRepository) Put(account AccountSnapshot) {
	if strings.TrimSpace(account.AccessToken) == "" && strings.TrimSpace(account.ID) == "" && !nonEmptyCredentialValue(rawCookie(account.Fields)) {
		return
	}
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
	if account, ok := r.accounts[key]; ok {
		return account, true
	}
	for _, account := range r.accounts {
		if account.AccessToken == key || account.ID == key {
			return account, true
		}
	}
	return AccountSnapshot{}, false
}

func (r *MemoryRepository) putLocked(account AccountSnapshot) {
	id := account.Identity()
	if _, exists := r.accounts[id]; !exists {
		r.order = append(r.order, id)
	}
	r.accounts[id] = account.clone()
}

func normalizeAccount(account AccountSnapshot) AccountSnapshot {
	account.AccessToken = strings.TrimSpace(account.AccessToken)
	account.ID = strings.TrimSpace(account.ID)
	if account.ID == "" {
		if account.AccessToken != "" {
			account.ID = opaqueAccountID(account.AccessToken)
		} else if cookie := rawCookie(account.Fields); cookie != nil && nonEmptyCredentialValue(cookie) {
			account.ID = opaqueCookieID(cookie)
		}
	}
	account.SourceType = NormalizeSourceType(account.SourceType)
	account.ChannelID = ChannelIDOf(account.SourceType, account.ChannelID)
	account.Status = NormalizeStatus(account.Status)
	if account.Status == "" {
		account.Status = StatusNormal
	}
	if account.Quota < 0 {
		account.Quota = 0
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

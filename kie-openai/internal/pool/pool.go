package pool

import (
	"context"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jiujiu532/kie-openai/internal/client"
	"github.com/jiujiu532/kie-openai/internal/config"
)

// KeyState tracks one API key's credit cache.
type KeyState struct {
	Key           string
	Credits       int
	LastChecked   time.Time
	DisabledUntil time.Time
	LastError     string
}

// Pool round-robins across multiple kie API keys with credit-aware selection.
type Pool struct {
	cfg     config.Config
	mu      sync.Mutex
	keys    []*KeyState
	rr      uint64
	clients map[string]*client.Client
}

func New(cfg config.Config) (*Pool, error) {
	if len(cfg.APIKeys) == 0 {
		return nil, fmt.Errorf("no kie API keys: set KIE_API_KEYS or KIE_API_KEY")
	}
	p := &Pool{
		cfg:     cfg,
		keys:    make([]*KeyState, 0, len(cfg.APIKeys)),
		clients: make(map[string]*client.Client, len(cfg.APIKeys)),
	}
	for _, k := range cfg.APIKeys {
		p.keys = append(p.keys, &KeyState{Key: k, Credits: -1})
		p.clients[k] = client.New(cfg, k)
	}
	return p, nil
}

func (p *Pool) Len() int { return len(p.keys) }

// Snapshot returns a copy of key states (credits only, keys masked).
func (p *Pool) Snapshot() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]map[string]any, 0, len(p.keys))
	now := time.Now()
	for _, k := range p.keys {
		disabled := k.DisabledUntil.After(now)
		out = append(out, map[string]any{
			"key_hint":        mask(k.Key),
			"credits":         k.Credits,
			"last_checked":    k.LastChecked.Unix(),
			"disabled":        disabled,
			"disabled_until":  k.DisabledUntil.Unix(),
			"last_error":      k.LastError,
		})
	}
	return out
}

// Acquire picks a key with enough credits and returns its client.
// estimatedCost is soft guidance; if all unknown, still tries round-robin.
func (p *Pool) Acquire(ctx context.Context, estimatedCost int) (*client.Client, *KeyState, error) {
	if estimatedCost < 1 {
		estimatedCost = p.cfg.MinCredits
	}
	// refresh stale credits (best-effort, non-blocking-ish: sequential short)
	p.refreshStale(ctx, 30*time.Second)

	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.keys)
	if n == 0 {
		return nil, nil, fmt.Errorf("empty key pool")
	}
	now := time.Now()
	start := int(atomic.AddUint64(&p.rr, 1)-1) % n

	var fallback *KeyState
	for i := 0; i < n; i++ {
		ks := p.keys[(start+i)%n]
		if ks.DisabledUntil.After(now) {
			continue
		}
		// credits unknown (-1) or enough
		if ks.Credits < 0 {
			if fallback == nil {
				fallback = ks
			}
			continue
		}
		if ks.Credits >= estimatedCost {
			return p.clients[ks.Key], ks, nil
		}
		// keep best positive as last resort
		if ks.Credits > 0 && (fallback == nil || fallback.Credits < ks.Credits) {
			fallback = ks
		}
	}
	if fallback != nil {
		return p.clients[fallback.Key], fallback, nil
	}
	return nil, nil, fmt.Errorf("no available kie key with credits (need ~%d); check KIE_API_KEYS balance", estimatedCost)
}

// MarkSuccess updates credit cache after a successful job (optional delta).
func (p *Pool) MarkSuccess(key string, remaining int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ks := p.find(key); ks != nil {
		if remaining >= 0 {
			ks.Credits = remaining
			ks.LastChecked = time.Now()
		}
		ks.LastError = ""
		ks.DisabledUntil = time.Time{}
	}
}

// MarkFailure disables key temporarily on auth / credit errors.
func (p *Pool) MarkFailure(key string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ks := p.find(key)
	if ks == nil {
		return
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	ks.LastError = msg

	// classify
	if be, ok := err.(*client.BizError); ok {
		switch be.Code {
		case 401:
			ks.DisabledUntil = time.Now().Add(30 * time.Minute)
			log.Printf("pool: disable key ...%s for 30m (auth)", mask(key))
		case 402:
			ks.Credits = 0
			ks.DisabledUntil = time.Now().Add(10 * time.Minute)
			log.Printf("pool: key ...%s out of credits, cooldown 10m", mask(key))
		case 429:
			ks.DisabledUntil = time.Now().Add(60 * time.Second)
		default:
			// soft cooldown
			ks.DisabledUntil = time.Now().Add(15 * time.Second)
		}
		return
	}
	low := msg
	if containsAny(low, "insufficient", "credit", "余额", "积分不足") {
		ks.Credits = 0
		ks.DisabledUntil = time.Now().Add(10 * time.Minute)
		return
	}
	if containsAny(low, "unauthorized", "invalid api", "401") {
		ks.DisabledUntil = time.Now().Add(30 * time.Minute)
	}
}

// Debit locally subtracts estimated cost after create (optimistic).
func (p *Pool) Debit(key string, cost int) {
	if cost <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if ks := p.find(key); ks != nil && ks.Credits > 0 {
		ks.Credits -= cost
		if ks.Credits < 0 {
			ks.Credits = 0
		}
	}
}

func (p *Pool) refreshStale(ctx context.Context, maxAge time.Duration) {
	type need struct {
		key string
		cli *client.Client
	}
	var todo []need
	now := time.Now()
	p.mu.Lock()
	for _, ks := range p.keys {
		if ks.DisabledUntil.After(now) {
			continue
		}
		if ks.LastChecked.IsZero() || now.Sub(ks.LastChecked) > maxAge {
			todo = append(todo, need{key: ks.Key, cli: p.clients[ks.Key]})
		}
	}
	p.mu.Unlock()

	// cap concurrent refresh
	for _, t := range todo {
		cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		n, err := t.cli.GetCredits(cctx)
		cancel()
		p.mu.Lock()
		if ks := p.find(t.key); ks != nil {
			ks.LastChecked = time.Now()
			if err != nil {
				ks.LastError = err.Error()
				// don't hard-disable on transient refresh errors
			} else {
				ks.Credits = n
				ks.LastError = ""
				if n <= 0 {
					ks.DisabledUntil = time.Now().Add(5 * time.Minute)
				}
			}
		}
		p.mu.Unlock()
	}
}

// RefreshAll forces credit check (for /healthz detail).
func (p *Pool) RefreshAll(ctx context.Context) {
	p.mu.Lock()
	keys := make([]string, len(p.keys))
	for i, k := range p.keys {
		keys[i] = k.Key
		k.LastChecked = time.Time{} // force
	}
	p.mu.Unlock()
	_ = keys
	p.refreshStale(ctx, 0)
}

func (p *Pool) find(key string) *KeyState {
	for _, k := range p.keys {
		if k.Key == key {
			return k
		}
	}
	return nil
}

func mask(k string) string {
	if len(k) <= 8 {
		return "****"
	}
	return k[:4] + "..." + k[len(k)-4:]
}

func containsAny(s string, subs ...string) bool {
	low := s
	for _, sub := range subs {
		if len(sub) == 0 {
			continue
		}
		if stringContainsFold(low, sub) {
			return true
		}
	}
	return false
}

func stringContainsFold(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 ||
		(func() bool {
			// simple case-insensitive contains
			S := []rune(s)
			Sub := []rune(sub)
			for i := 0; i+len(Sub) <= len(S); i++ {
				ok := true
				for j := 0; j < len(Sub); j++ {
					a, b := S[i+j], Sub[j]
					if a >= 'A' && a <= 'Z' {
						a += 32
					}
					if b >= 'A' && b <= 'Z' {
						b += 32
					}
					if a != b {
						ok = false
						break
					}
				}
				if ok {
					return true
				}
			}
			return false
		})())
}

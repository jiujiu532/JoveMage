package proxy

import (
	"math/rand"
	"sync"
	"time"
)

type Selection struct {
	ProxyURL              string
	GroupID               string
	GroupName             string
	NodeID                string
	NodeName              string
	ImageConcurrencyLimit int
}

func (s Selection) EgressKey() string {
	if s.GroupID != "" && s.NodeID != "" {
		return "group:" + s.GroupID + ":" + s.NodeID
	}
	return EgressKeyForProxy(s.ProxyURL)
}

func (s Selection) EgressLabel() string {
	if s.GroupID != "" && s.NodeID != "" {
		name := s.NodeName
		if name == "" {
			name = s.NodeID
		}
		return s.GroupID + "/" + name
	}
	return EgressKeyForProxy(s.ProxyURL)
}

type selectorState struct {
	rr int
	at time.Time
	ix int
}

type selectorKey struct {
	group    string
	channel  string
	resource string
}

// Selector 按组策略选节点：random / round_robin / time_window。
// 跳过 disabled / cooldown / 空 URL；RR 与时间窗按 group/channel/resource 隔离。
type Selector struct {
	mu     sync.Mutex
	health *HealthTracker
	rand   *rand.Rand
	now    func() time.Time
	states map[selectorKey]*selectorState
}

func NewSelector(health *HealthTracker, now func() time.Time) *Selector {
	if now == nil {
		now = time.Now
	}
	if health == nil {
		health = NewHealthTracker(HealthConfig{Now: now})
	}
	return &Selector{
		health: health,
		rand:   rand.New(rand.NewSource(now().UnixNano())),
		now:    now,
		states: map[selectorKey]*selectorState{},
	}
}

func (s *Selector) Select(group Group, iso Isolation) (Selection, bool) {
	sel, ok, _ := s.SelectAvailable(group, iso, nil)
	return sel, ok
}

func (s *Selector) SelectAvailable(group Group, iso Isolation, inflight map[string]int) (sel Selection, ok bool, busy bool) {
	if !group.IsEnabled() {
		return Selection{}, false, false
	}
	now := s.now()
	iso = isolationNorm(iso)
	live := s.eligible(group, iso, now)
	if len(live) == 0 {
		return Selection{}, false, false
	}
	available := live
	if inflight != nil {
		available = make([]Node, 0, len(live))
		for _, node := range live {
			limit := node.ImageConcurrencyLimit
			if limit <= 0 {
				available = append(available, node)
				continue
			}
			key := "group:" + group.ID + ":" + node.ID
			if inflight[key] < limit {
				available = append(available, node)
			}
		}
		if len(available) == 0 {
			return Selection{}, false, true
		}
	}
	index := s.pickIndex(group, iso, available, now)
	node := available[index]
	return Selection{
		ProxyURL:              node.URL,
		GroupID:               group.ID,
		GroupName:             group.Name,
		NodeID:                node.ID,
		NodeName:              node.Name,
		ImageConcurrencyLimit: node.ImageConcurrencyLimit,
	}, true, false
}

func (s *Selector) eligible(group Group, iso Isolation, now time.Time) []Node {
	out := make([]Node, 0, len(group.Nodes))
	for _, node := range group.Nodes {
		if !node.IsEnabled() || stringsTrim(node.URL) == "" {
			continue
		}
		if s.health != nil && s.health.InCooldown(group.ID, node.ID, iso, now) {
			continue
		}
		if !node.CooldownUntil.IsZero() && node.CooldownUntil.After(now) {
			continue
		}
		out = append(out, node)
	}
	return out
}

func (s *Selector) pickIndex(group Group, iso Isolation, live []Node, now time.Time) int {
	key := selectorKey{group: group.ID, channel: iso.Channel, resource: iso.Resource}
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.states[key]
	if state == nil {
		state = &selectorState{}
		s.states[key] = state
	}
	switch group.Strategy {
	case StrategyRoundRobin:
		index := state.rr % len(live)
		state.rr++
		return index
	case StrategyTimeWindow:
		window := time.Duration(group.RotationIntervalMinutes * float64(time.Minute))
		if window <= 0 {
			window = time.Minute
		}
		if state.at.IsZero() || now.Sub(state.at) >= window || state.ix >= len(live) {
			state.ix = state.rr % len(live)
			state.rr++
			state.at = now
		}
		if state.ix >= len(live) {
			state.ix = 0
		}
		return state.ix
	default:
		return s.rand.Intn(len(live))
	}
}

func stringsTrim(value string) string { return clean(value) }

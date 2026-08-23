package proxy

import (
	"strings"
	"sync"
	"time"
)

const DefaultHealthCooldown = 30 * time.Second

type HealthConfig struct {
	Cooldown time.Duration
	Now      func() time.Time
}

type HealthSnapshot struct {
	GroupID       string
	NodeID        string
	Channel       string
	Resource      string
	Status        string
	LatencyMS     int
	FailCount     int
	LastError     string
	LastCheckedAt time.Time
	LastErrorAt   time.Time
	CooldownUntil time.Time
}

type healthRecord struct {
	latencyMS     int
	failCount     int
	lastError     string
	lastCheckedAt time.Time
	lastErrorAt   time.Time
	cooldownUntil time.Time
}

type healthKey struct {
	group    string
	node     string
	channel  string
	resource string
}

// HealthTracker 记录 latency/status/fail_count/cooldown。失败节点进入冷却，不删除账号、不写配置。
type HealthTracker struct {
	mu       sync.Mutex
	cooldown time.Duration
	now      func() time.Time
	records  map[healthKey]*healthRecord
}

func NewHealthTracker(cfg HealthConfig) *HealthTracker {
	cooldown := cfg.Cooldown
	if cooldown <= 0 {
		cooldown = DefaultHealthCooldown
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &HealthTracker{
		cooldown: cooldown,
		now:      now,
		records:  map[healthKey]*healthRecord{},
	}
}

func (h *HealthTracker) RecordSuccess(groupID, nodeID string, iso Isolation, latencyMS int) HealthSnapshot {
	return h.mutate(groupID, nodeID, iso, func(rec *healthRecord, now time.Time) {
		rec.latencyMS = max(0, latencyMS)
		rec.failCount = 0
		rec.lastError = ""
		rec.lastCheckedAt = now
		rec.cooldownUntil = time.Time{}
	})
}

func (h *HealthTracker) RecordFailure(groupID, nodeID string, iso Isolation, latencyMS int, errText string) HealthSnapshot {
	return h.mutate(groupID, nodeID, iso, func(rec *healthRecord, now time.Time) {
		rec.latencyMS = max(0, latencyMS)
		rec.failCount++
		rec.lastError = strings.TrimSpace(errText)
		rec.lastCheckedAt = now
		rec.lastErrorAt = now
		rec.cooldownUntil = now.Add(h.cooldown)
	})
}

func (h *HealthTracker) Status(groupID, nodeID string, iso Isolation) HealthSnapshot {
	key := makeHealthKey(groupID, nodeID, iso)
	h.mu.Lock()
	defer h.mu.Unlock()
	rec := h.records[key]
	now := h.now()
	return snapshotHealth(key, rec, now)
}

func (h *HealthTracker) InCooldown(groupID, nodeID string, iso Isolation, now time.Time) bool {
	key := makeHealthKey(groupID, nodeID, iso)
	h.mu.Lock()
	defer h.mu.Unlock()
	rec := h.records[key]
	if rec == nil {
		return false
	}
	return rec.cooldownUntil.After(now)
}

func (h *HealthTracker) Overlay(group Group, iso Isolation, now time.Time) Group {
	out := group.Clone()
	if now.IsZero() {
		now = h.now()
	}
	iso = isolationNorm(iso)
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, node := range out.Nodes {
		key := healthKey{group: group.ID, node: node.ID, channel: iso.Channel, resource: iso.Resource}
		rec := h.records[key]
		if rec == nil {
			continue
		}
		out.Nodes[i].LastLatencyMS = rec.latencyMS
		out.Nodes[i].FailCount = rec.failCount
		out.Nodes[i].LastError = rec.lastError
		out.Nodes[i].LastCheckedAt = rec.lastCheckedAt
		out.Nodes[i].LastErrorAt = rec.lastErrorAt
		out.Nodes[i].CooldownUntil = rec.cooldownUntil
	}
	return out
}

func (h *HealthTracker) mutate(groupID, nodeID string, iso Isolation, fn func(*healthRecord, time.Time)) HealthSnapshot {
	key := makeHealthKey(groupID, nodeID, iso)
	h.mu.Lock()
	defer h.mu.Unlock()
	rec := h.records[key]
	if rec == nil {
		rec = &healthRecord{}
		h.records[key] = rec
	}
	now := h.now()
	fn(rec, now)
	return snapshotHealth(key, rec, now)
}

func snapshotHealth(key healthKey, rec *healthRecord, now time.Time) HealthSnapshot {
	out := HealthSnapshot{
		GroupID:  key.group,
		NodeID:   key.node,
		Channel:  key.channel,
		Resource: key.resource,
		Status:   "idle",
	}
	if rec == nil {
		return out
	}
	out.LatencyMS = rec.latencyMS
	out.FailCount = rec.failCount
	out.LastError = rec.lastError
	out.LastCheckedAt = rec.lastCheckedAt
	out.LastErrorAt = rec.lastErrorAt
	out.CooldownUntil = rec.cooldownUntil
	switch {
	case rec.cooldownUntil.After(now):
		out.Status = "cooldown"
	case rec.failCount > 0:
		out.Status = "failed"
	case !rec.lastCheckedAt.IsZero():
		out.Status = "ok"
	}
	return out
}

func makeHealthKey(groupID, nodeID string, iso Isolation) healthKey {
	iso = isolationNorm(iso)
	return healthKey{
		group:    slugID(stripPrefix(groupID, "group:")),
		node:     slugID(nodeID),
		channel:  iso.Channel,
		resource: iso.Resource,
	}
}

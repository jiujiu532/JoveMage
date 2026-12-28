package usage

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/observability"
)

const (
	ActionImage   = "image"
	ActionVideo   = "video"
	ActionEdit    = "edit"
	ActionChat    = "chat"
	ActionRefresh = "refresh"
	ActionCircuit = "circuit"

	ResultSuccess  = "success"
	ResultFailed   = "failed"
	ResultRefunded = "refunded"
	ResultOpen     = "open"

	DailyAggregateNote = "daily_aggregate"
	DefaultQueryLimit  = 100
	MaxQueryLimit      = 1000
	MaxNoteLength      = 1000
)

var allowedActions = map[string]struct{}{
	ActionImage:   {},
	ActionVideo:   {},
	ActionEdit:    {},
	ActionChat:    {},
	ActionRefresh: {},
	ActionCircuit: {},
}

var allowedResults = map[string]struct{}{
	ResultSuccess:  {},
	ResultFailed:   {},
	ResultRefunded: {},
	ResultOpen:     {},
}

type Cost struct {
	Credits    float64 `json:"credits,omitempty"`
	Quota      float64 `json:"quota,omitempty"`
	Kind       string  `json:"kind,omitempty"`
	Aggregated bool    `json:"aggregated,omitempty"`
	Raw        map[string]any
}

func (c Cost) Map() map[string]any {
	out := map[string]any{}
	for key, value := range c.Raw {
		out[key] = value
	}
	if c.Credits != 0 || hasRaw(c.Raw, "credits") {
		out["credits"] = compactNumber(c.Credits)
	}
	if c.Quota != 0 || hasRaw(c.Raw, "quota") {
		out["quota"] = compactNumber(c.Quota)
	}
	if c.Kind != "" {
		out["kind"] = c.Kind
	}
	if c.Aggregated {
		out["aggregated"] = true
	}
	return out
}

type Entry struct {
	ID         string
	TS         float64
	TraceID    string
	Channel    string
	AccountID  string
	Action     string
	Model      string
	Cost       Cost
	Result     string
	UpstreamID string
	Note       string
	AttemptSeq *int
	ElapsedMS  *int
	Extra      map[string]any
}

func (e Entry) Clone() Entry {
	out := e
	out.Cost.Raw = cloneMap(e.Cost.Raw)
	out.Extra = cloneMap(e.Extra)
	if e.AttemptSeq != nil {
		value := *e.AttemptSeq
		out.AttemptSeq = &value
	}
	if e.ElapsedMS != nil {
		value := *e.ElapsedMS
		out.ElapsedMS = &value
	}
	return out
}

func (e Entry) IsAggregate() bool {
	if strings.TrimSpace(e.Note) == DailyAggregateNote {
		return true
	}
	return e.Cost.Aggregated
}

type Query struct {
	AccountID string
	TraceID   string
	Channel   string
	// Operation 对应 Entry.Action（image/video/edit/chat/refresh/circuit），
	// 管理台 usage 只读 API 用 operation 入参筛选 action。
	Operation string
	From      *float64
	To        *float64
	Limit     int
}

type AggregateRow struct {
	Channel    string
	AccountID  string
	Action     string
	Result     string
	CallerKind string
	APIKeyID   string
	CallerID   string
	Count      int
	Credits    float64
	Quota      float64
}

func (r AggregateRow) HasAttribution() bool {
	return strings.TrimSpace(r.CallerKind) != "" ||
		strings.TrimSpace(r.APIKeyID) != "" ||
		strings.TrimSpace(r.CallerID) != ""
}

func (r AggregateRow) AsEntry(dayStart float64) Entry {
	extra := map[string]any{"count": r.Count}
	if kind := strings.TrimSpace(r.CallerKind); kind != "" {
		extra["caller_kind"] = kind
	}
	if keyID := strings.TrimSpace(r.APIKeyID); keyID != "" {
		extra["api_key_id"] = keyID
	}
	if callerID := strings.TrimSpace(r.CallerID); callerID != "" {
		extra["caller_id"] = callerID
	}
	return Entry{
		ID:        newID(),
		TS:        dayStart,
		TraceID:   "aggregate",
		Channel:   r.Channel,
		AccountID: r.AccountID,
		Action:    r.Action,
		Result:    r.Result,
		Note:      DailyAggregateNote,
		Cost: Cost{
			Credits:    r.Credits,
			Quota:      r.Quota,
			Aggregated: true,
			Raw: map[string]any{
				"credits":    compactNumber(r.Credits),
				"quota":      compactNumber(r.Quota),
				"aggregated": true,
				"count":      r.Count,
			},
		},
		Extra: extra,
	}
}

type Ledger struct {
	mu      sync.Mutex
	now     func() time.Time
	entries []Entry
}

func NewLedger() *Ledger {
	return &Ledger{now: time.Now}
}

func (l *Ledger) WithClock(now func() time.Time) *Ledger {
	if now != nil {
		l.now = now
	}
	return l
}

func (l *Ledger) Append(raw Entry) (Entry, bool) {
	entry, ok := Normalize(raw, l.now().UTC().Unix())
	if !ok {
		return Entry{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, entry)
	return entry.Clone(), true
}

func (l *Ledger) Query(query Query) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return Filter(cloneEntries(l.entries), query)
}

func (l *Ledger) All() []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return cloneEntries(l.entries)
}

func (l *Ledger) Retain(cutoff float64) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := make([]Entry, 0, len(l.entries))
	deleted := 0
	for _, entry := range l.entries {
		if entry.IsAggregate() || entry.TS >= cutoff {
			kept = append(kept, entry)
			continue
		}
		deleted++
	}
	l.entries = kept
	return deleted
}

func (l *Ledger) Cap(limit int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = Cap(l.entries, limit)
}

func (l *Ledger) AggregateDaily(dayStart, dayEnd float64) []AggregateRow {
	l.mu.Lock()
	defer l.mu.Unlock()
	return Aggregate(l.entries, dayStart, dayEnd)
}

func Normalize(raw Entry, fallbackTS int64) (Entry, bool) {
	traceID := strings.TrimSpace(raw.TraceID)
	channel := strings.TrimSpace(raw.Channel)
	accountID := strings.TrimSpace(raw.AccountID)
	action := strings.ToLower(strings.TrimSpace(raw.Action))
	result := strings.ToLower(strings.TrimSpace(raw.Result))
	if traceID == "" || channel == "" || accountID == "" {
		return Entry{}, false
	}
	if _, ok := allowedActions[action]; !ok {
		return Entry{}, false
	}
	if _, ok := allowedResults[result]; !ok {
		return Entry{}, false
	}
	ts := raw.TS
	if ts <= 0 {
		ts = float64(fallbackTS)
	}
	entry := Entry{
		ID:         strings.TrimSpace(raw.ID),
		TS:         ts,
		TraceID:    traceID,
		Channel:    channel,
		AccountID:  accountID,
		Action:     action,
		Model:      strings.TrimSpace(raw.Model),
		Cost:       normalizeCost(raw.Cost),
		Result:     result,
		UpstreamID: strings.TrimSpace(raw.UpstreamID),
		Note:       redactNote(raw.Note),
		AttemptSeq: cloneInt(raw.AttemptSeq),
		ElapsedMS:  cloneInt(raw.ElapsedMS),
		Extra:      sanitizeExtra(raw.Extra),
	}
	if entry.ID == "" {
		entry.ID = newID()
	}
	return entry, true
}

func Filter(items []Entry, query Query) []Entry {
	matched := make([]Entry, 0)
	for _, item := range items {
		if query.AccountID != "" && item.AccountID != query.AccountID {
			continue
		}
		if query.TraceID != "" && item.TraceID != query.TraceID {
			continue
		}
		if query.Channel != "" && item.Channel != query.Channel {
			continue
		}
		if query.Operation != "" && item.Action != query.Operation {
			continue
		}
		if query.From != nil && item.TS < *query.From {
			continue
		}
		if query.To != nil && item.TS > *query.To {
			continue
		}
		matched = append(matched, item.Clone())
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].TS == matched[j].TS {
			return matched[i].ID > matched[j].ID
		}
		return matched[i].TS > matched[j].TS
	})
	limit := query.Limit
	if limit <= 0 {
		limit = DefaultQueryLimit
	}
	if limit > MaxQueryLimit {
		limit = MaxQueryLimit
	}
	if len(matched) > limit {
		matched = matched[:limit]
	}
	return matched
}

func Aggregate(items []Entry, dayStart, dayEnd float64) []AggregateRow {
	type key struct {
		channel    string
		accountID  string
		action     string
		result     string
		callerKind string
		apiKeyID   string
		callerID   string
	}
	buckets := map[key]*AggregateRow{}
	for _, item := range items {
		if item.IsAggregate() {
			continue
		}
		if item.TS < dayStart || item.TS >= dayEnd {
			continue
		}
		callerKind, apiKeyID, callerID := extractEntryAttribution(item)
		k := key{item.Channel, item.AccountID, item.Action, item.Result, callerKind, apiKeyID, callerID}
		bucket := buckets[k]
		if bucket == nil {
			bucket = &AggregateRow{
				Channel:    item.Channel,
				AccountID:  item.AccountID,
				Action:     item.Action,
				Result:     item.Result,
				CallerKind: callerKind,
				APIKeyID:   apiKeyID,
				CallerID:   callerID,
			}
			buckets[k] = bucket
		}
		bucket.Count++
		bucket.Credits += item.Cost.Credits
		bucket.Quota += item.Cost.Quota
	}
	rows := make([]AggregateRow, 0, len(buckets))
	for _, bucket := range buckets {
		rows = append(rows, *bucket)
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Channel != b.Channel {
			return a.Channel < b.Channel
		}
		if a.AccountID != b.AccountID {
			return a.AccountID < b.AccountID
		}
		if a.Action != b.Action {
			return a.Action < b.Action
		}
		if a.Result != b.Result {
			return a.Result < b.Result
		}
		if a.CallerKind != b.CallerKind {
			return a.CallerKind < b.CallerKind
		}
		if a.APIKeyID != b.APIKeyID {
			return a.APIKeyID < b.APIKeyID
		}
		return a.CallerID < b.CallerID
	})
	return rows
}

func extractEntryAttribution(item Entry) (callerKind, apiKeyID, callerID string) {
	if item.Extra == nil {
		return "", "", ""
	}
	return extractUsageAttribution(map[string]any{"extra": item.Extra})
}

func Cap(items []Entry, limit int) []Entry {
	if limit <= 0 || len(items) <= limit {
		return cloneEntries(items)
	}
	aggregates := make([]Entry, 0)
	details := make([]Entry, 0)
	for _, item := range items {
		if item.IsAggregate() {
			aggregates = append(aggregates, item.Clone())
			continue
		}
		details = append(details, item.Clone())
	}
	sort.SliceStable(details, func(i, j int) bool {
		if details[i].TS == details[j].TS {
			return details[i].ID < details[j].ID
		}
		return details[i].TS < details[j].TS
	})
	keep := limit - len(aggregates)
	if keep < 0 {
		keep = 0
	}
	if keep < len(details) {
		details = details[len(details)-keep:]
	}
	return append(aggregates, details...)
}

func Matches(entry Entry, query Query) bool {
	filtered := Filter([]Entry{entry}, Query{
		AccountID: query.AccountID,
		TraceID:   query.TraceID,
		Channel:   query.Channel,
		Operation: query.Operation,
		From:      query.From,
		To:        query.To,
		Limit:     MaxQueryLimit,
	})
	return len(filtered) == 1
}

func redactNote(note string) string {
	text := strings.TrimSpace(note)
	if text == "" || text == DailyAggregateNote {
		return text
	}
	redacted := observability.RedactAuth(text, MaxNoteLength)
	sanitized := observability.SanitizeValue(redacted)
	out, _ := sanitized.(string)
	if out == "" {
		out = redacted
	}
	return observability.DiagnosticExcerpt(out, MaxNoteLength)
}

func sanitizeExtra(extra map[string]any) map[string]any {
	if extra == nil {
		return nil
	}
	sanitized := observability.SanitizeValue(cloneMap(extra))
	if object, ok := sanitized.(map[string]any); ok {
		return object
	}
	return cloneMap(extra)
}

func normalizeCost(cost Cost) Cost {
	raw := cloneMap(cost.Raw)
	if raw == nil {
		raw = map[string]any{}
	}
	// Cost.Raw may originate from an admin-managed append request. Keep the
	// numeric/kind fields available for normalization, but sanitize the complete
	// nested map before it can reach channel_usage.json or a public projection.
	if sanitized := observability.SanitizeValue(raw); sanitized != nil {
		if sanitizedMap, ok := sanitized.(map[string]any); ok {
			raw = sanitizedMap
		}
	}
	if cost.Credits == 0 {
		if n, ok := asFloat(raw["credits"]); ok {
			cost.Credits = n
		}
	}
	if cost.Quota == 0 {
		if n, ok := asFloat(raw["quota"]); ok {
			cost.Quota = n
		}
	}
	if cost.Kind == "" {
		if text, ok := raw["kind"].(string); ok {
			cost.Kind = strings.TrimSpace(text)
		}
	}
	if !cost.Aggregated {
		cost.Aggregated = asBool(raw["aggregated"])
	}
	cost.Raw = raw
	return cost
}

func cloneEntries(items []Entry) []Entry {
	out := make([]Entry, 0, len(items))
	for _, item := range items {
		out = append(out, item.Clone())
	}
	return out
}

func cloneInt(value *int) *int {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func cloneMap(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		out := make(map[string]any, len(value))
		for key, item := range value {
			out[key] = item
		}
		return out
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func compactNumber(value float64) any {
	if value == float64(int64(value)) {
		return int64(value)
	}
	return value
}

func hasRaw(raw map[string]any, key string) bool {
	if raw == nil {
		return false
	}
	_, ok := raw[key]
	return ok
}

func asFloat(value any) (float64, bool) {
	switch typed := value.(type) {
	case nil:
		return 0, false
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		n, err := typed.Float64()
		return n, err == nil
	case string:
		n, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func asBool(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on":
			return true
		default:
			return false
		}
	default:
		return false
	}
}

func newID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buf[:])
}

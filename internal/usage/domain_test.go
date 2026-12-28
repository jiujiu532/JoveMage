package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// newUsageDomain 构造写向 TempDir 的 UsageDomain；initial 非空时先写入
// channel_usage.json（裸 JSON list），并生成 `.bak` 恢复副本。
func newUsageDomain(t *testing.T, initial string) (*UsageDomain, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "channel_usage.json")
	if initial != "" {
		mustWriteUsage(t, path, initial)
	}
	return NewUsageDomain(path), path
}

// mustReadUsageItems 读取 channel_usage.json 原始字节并按裸 JSON list 解码。
func mustReadUsageItems(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var items []map[string]any
	if err := jsonio.Unmarshal(raw, &items); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return items
}

// mustWriteUsage 用 writeUsageAtomic 语义写初始 channel_usage.json（与 commit 相同
// 选项），保证主文件与 `.bak` 一致。
func mustWriteUsage(t *testing.T, path, content string) {
	t.Helper()
	var items []map[string]any
	if err := jsonio.Unmarshal([]byte(content), &items); err != nil {
		t.Fatal(err)
	}
	if err := writeUsageAtomic(context.Background(), path, items); err != nil {
		t.Fatal(err)
	}
}

func u64p(v uint64) *uint64 { return &v }

// makeEntry 构造一条归一化前的 usage Entry 测试样本。
func makeEntry(id, action, result string, ts float64) Entry {
	return Entry{
		ID:        id,
		TS:        ts,
		TraceID:   "tr-" + id,
		Channel:   "test",
		AccountID: "acc1",
		Action:    action,
		Model:     "gpt-test",
		Result:    result,
		Cost:      Cost{Credits: 1, Quota: 2},
	}
}

func TestAppendPersistsNormalizedEntryAndPreservesUnknownFields(t *testing.T) {
	t.Parallel()
	initial := `[{"id":"existing","ts":100,"trace_id":"tr-x","channel":"test","account_id":"acc1","action":"image","result":"success","cost":{"credits":5},"custom":"保留","big":9007199254740993}]`
	domain, path := newUsageDomain(t, initial)

	result, err := domain.Append(context.Background(), makeEntry("new-1", "chat", "failed", 200), WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != 1 || result.CurrentGeneration != 1 || result.PreviousGeneration != 0 {
		t.Fatalf("generation = %+v", result)
	}
	if result.Idempotent || result.Degraded {
		t.Fatalf("result flags = %+v", result)
	}
	if got := domain.Generation(); got != 1 {
		t.Fatalf("domain generation = %d", got)
	}
	if result.Item["trace_id"] != "tr-new-1" {
		t.Fatalf("item = %+v", result.Item)
	}
	items := mustReadUsageItems(t, path)
	if len(items) != 2 {
		t.Fatalf("items = %+v", items)
	}
	// unknown 字段与大整数原样保留。
	if items[0]["custom"] != "保留" {
		t.Fatalf("unknown field lost: %+v", items[0])
	}
	if big, ok := items[0]["big"].(json.Number); !ok || big.String() != "9007199254740993" {
		t.Fatalf("big int precision lost: %T %v", items[0]["big"], items[0]["big"])
	}
	if items[1]["id"] != "new-1" || items[1]["action"] != "chat" || items[1]["result"] != "failed" {
		t.Fatalf("new item = %+v", items[1])
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("expected backup: %v", err)
	}
}

// jsonNumberString 是 json.Number 的字符串形态（UseNumber 解码后保留大整数）。
type jsonNumberString = string

// TestAppendCostRawSanitized 验证 cost.Raw 中 token/cookie/password/secret 类键在
// Normalize 时被脱敏，既不落库也不回显到 append 响应（对齐 domain 文档“cost 与
// note/extra 一样在 Normalize 时 redact/sanitize”的约束）。
func TestAppendCostRawSanitized(t *testing.T) {
	t.Parallel()
	domain, path := newUsageDomain(t, "")
	entry := makeEntry("sec-cost", "chat", "success", 100)
	entry.Cost = Cost{Raw: map[string]any{
		"credits":      float64(1),
		"quota":        float64(2),
		"access_token": "sk-live-secret-token-abcdefghijklm",
		"password":     "super-secret-pw",
		"secret":       "opaque-secret-value",
	}}
	result, err := domain.Append(context.Background(), entry, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	cost := result.Item["cost"].(map[string]any)
	if text := asString(cost["access_token"]); strings.Contains(text, "sk-live-secret-token") {
		t.Fatalf("cost.access_token leaked in response: %q", text)
	}
	if text := asString(cost["password"]); strings.Contains(text, "super-secret") {
		t.Fatalf("cost.password leaked in response: %q", text)
	}
	if text := asString(cost["secret"]); strings.Contains(text, "opaque-secret") {
		t.Fatalf("cost.secret leaked in response: %q", text)
	}
	// 合法数值字段保留。
	if usageFloat(cost["credits"]) != 1 || usageFloat(cost["quota"]) != 2 {
		t.Fatalf("cost numeric fields altered: %+v", cost)
	}
	// 磁盘上同样已脱敏。
	items := mustReadUsageItems(t, path)
	persisted := items[0]["cost"].(map[string]any)
	rawJSON, _ := json.Marshal(persisted)
	rawText := string(rawJSON)
	if strings.Contains(rawText, "sk-live-secret-token") || strings.Contains(rawText, "super-secret") || strings.Contains(rawText, "opaque-secret") {
		t.Fatalf("cost credential persisted on disk: %s", rawText)
	}
}

// TestAppendValidationRejectedBeforeOwnerGate 验证非法条目在 owner 门控之前返回
// validation error（即使 owner 未激活也返回 400 语义），且不写文件。
func TestAppendValidationRejectedBeforeOwnerGate(t *testing.T) {
	t.Parallel()
	domain, path := newUsageDomain(t, "")
	// 缺 trace_id → Normalize 拒绝。
	bad := makeEntry("bad-1", "chat", "success", 100)
	bad.TraceID = ""
	_, err := domain.Append(context.Background(), bad, WriteMeta{}, Actor{ID: "admin"})
	var validation *UsageValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("expected validation error, got %T: %v", err, err)
	}
	// 非法 action。
	badAction := makeEntry("bad-2", "bogus", "success", 100)
	_, err = domain.Append(context.Background(), badAction, WriteMeta{}, Actor{ID: "admin"})
	if !errors.As(err, &validation) {
		t.Fatalf("expected validation error for action, got %T: %v", err, err)
	}
	// 非法 result。
	badResult := makeEntry("bad-3", "chat", "bogus", 100)
	_, err = domain.Append(context.Background(), badResult, WriteMeta{}, Actor{ID: "admin"})
	if !errors.As(err, &validation) {
		t.Fatalf("expected validation error for result, got %T: %v", err, err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("validation failure must not create channel_usage.json")
	}
}

// TestAppendDedupExistingIDIsNoop 验证目标 id 已存在时是纯 no-op：不写盘、不推进
// generation、不占用 idempotency key。
func TestAppendDedupExistingIDIsNoop(t *testing.T) {
	t.Parallel()
	initial := `[{"id":"dup","ts":100,"trace_id":"tr-dup","channel":"test","account_id":"acc1","action":"image","result":"success"}]`
	domain, path := newUsageDomain(t, initial)

	entry := makeEntry("dup", "image", "success", 200)
	result, err := domain.Append(context.Background(), entry, WriteMeta{IdempotencyKey: "key-dup"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Idempotent {
		t.Fatal("dedup no-op must not report idempotent replay")
	}
	if result.Generation != 0 || result.CurrentGeneration != 0 {
		t.Fatalf("dedup no-op must not advance generation: %+v", result)
	}
	items := mustReadUsageItems(t, path)
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	// 该 idempotency key 未被占用：同 key 用于另一 id 应当正常写入。
	if _, err := domain.Append(context.Background(), makeEntry("other", "chat", "success", 300), WriteMeta{IdempotencyKey: "key-dup"}, Actor{ID: "admin"}); err != nil {
		t.Fatalf("key must not be consumed by dedup no-op: %v", err)
	}
}

func TestAppendGenerationConflict(t *testing.T) {
	t.Parallel()
	domain, _ := newUsageDomain(t, "")
	if _, err := domain.Append(context.Background(), makeEntry("a", "chat", "success", 100), WriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	_, err := domain.Append(context.Background(), makeEntry("b", "chat", "success", 200), WriteMeta{ExpectedGeneration: u64p(0)}, Actor{ID: "admin"})
	var conflict *UsageGenerationConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("expected generation conflict, got %T: %v", err, err)
	}
	if conflict.Expected != 0 || conflict.Current != 1 {
		t.Fatalf("conflict = %+v", conflict)
	}
}

func TestAppendIdempotentReplayAndConflict(t *testing.T) {
	t.Parallel()
	domain, path := newUsageDomain(t, "")
	body := WriteMeta{IdempotencyKey: "idem-append"}
	first, err := domain.Append(context.Background(), makeEntry("a", "chat", "success", 100), body, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Generation != 1 || first.Idempotent {
		t.Fatalf("first = %+v", first)
	}
	replay, err := domain.Append(context.Background(), makeEntry("a", "chat", "success", 100), body, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !replay.Idempotent || replay.Generation != first.Generation || replay.CurrentGeneration != 1 {
		t.Fatalf("replay = %+v", replay)
	}
	items := mustReadUsageItems(t, path)
	if len(items) != 1 {
		t.Fatalf("replay must not duplicate: %+v", items)
	}
	// 同 key 不同请求（不同 fingerprint）→ conflict。
	_, err = domain.Append(context.Background(), makeEntry("b", "chat", "failed", 200), body, Actor{ID: "admin"})
	var idem *UsageIdempotencyConflictError
	if !errors.As(err, &idem) {
		t.Fatalf("expected idempotency conflict, got %T: %v", err, err)
	}
}

// TestAppendEmptyPathOrNilDomainNotEnabled 验证 path 为空或 nil 域时返回 UsageWriteNotEnabledError。
func TestAppendEmptyPathOrNilDomainNotEnabled(t *testing.T) {
	t.Parallel()
	emptyDomain := NewUsageDomain("   ")
	_, err := emptyDomain.Append(context.Background(), makeEntry("a", "chat", "success", 100), WriteMeta{}, Actor{ID: "admin"})
	var notEnabled *UsageWriteNotEnabledError
	if !errors.As(err, &notEnabled) {
		t.Fatalf("empty path expected write-not-enabled, got %T: %v", err, err)
	}
	_, err = emptyDomain.RunRetention(context.Background(), 0, WriteMeta{}, Actor{ID: "admin"})
	if !errors.As(err, &notEnabled) {
		t.Fatalf("empty path retention expected write-not-enabled, got %T: %v", err, err)
	}

	var nilDomain *UsageDomain
	_, err = nilDomain.Append(context.Background(), makeEntry("a", "chat", "success", 100), WriteMeta{}, Actor{ID: "admin"})
	if !errors.As(err, &notEnabled) {
		t.Fatalf("nil domain expected write-not-enabled, got %T: %v", err, err)
	}
}

func TestAppendBackupErrorIsCommittedDegraded(t *testing.T) {
	t.Parallel()
	domain, path := newUsageDomain(t, `[{"id":"a","ts":100,"trace_id":"tr-a","channel":"test","account_id":"acc1","action":"image","result":"success"}]`)
	domain.writeFn = func(ctx context.Context, p string, items []map[string]any) error {
		if err := writeUsageAtomic(ctx, p, items); err != nil {
			return err
		}
		return &jsonio.BackupError{Path: p, Backup: jsonio.BackupPath(p), Err: errors.New("injected backup failure")}
	}
	result, err := domain.Append(context.Background(), makeEntry("b", "chat", "success", 200), WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Degraded {
		t.Fatalf("expected degraded, got %+v", result)
	}
	if result.Generation != 1 {
		t.Fatalf("generation = %d, want 1", result.Generation)
	}
	if items := mustReadUsageItems(t, path); len(items) != 2 {
		t.Fatalf("primary must contain new item: %+v", items)
	}
}

// TestAppendWriteFailureRestoresSnapshot 验证 primary 写失败时用写前快照恢复，generation 不推进。
func TestAppendWriteFailureRestoresSnapshot(t *testing.T) {
	t.Parallel()
	initial := `[{"id":"a","ts":100,"trace_id":"tr-a","channel":"test","account_id":"acc1","action":"image","result":"success"}]`
	domain, path := newUsageDomain(t, initial)
	domain.writeFn = func(ctx context.Context, p string, items []map[string]any) error {
		return errors.New("injected primary write failure")
	}
	_, err := domain.Append(context.Background(), makeEntry("b", "chat", "success", 200), WriteMeta{}, Actor{ID: "admin"})
	if err == nil || !strings.Contains(err.Error(), "injected primary write failure") {
		t.Fatalf("write failure error = %v", err)
	}
	if got := domain.Generation(); got != 0 {
		t.Fatalf("generation advanced on failed write: %d", got)
	}
	if got := mustReadUsageItems(t, path); len(got) != 1 || got[0]["id"] != "a" {
		t.Fatalf("snapshot not restored: %+v", got)
	}
}

// TestAppendReadBackMismatchRestoresSnapshot 验证 read-back 与 candidate 不一致时恢复快照。
func TestAppendReadBackMismatchRestoresSnapshot(t *testing.T) {
	t.Parallel()
	initial := `[{"id":"a","ts":100,"trace_id":"tr-a","channel":"test","account_id":"acc1","action":"image","result":"success"}]`
	domain, path := newUsageDomain(t, initial)
	domain.writeFn = func(ctx context.Context, p string, items []map[string]any) error {
		return writeUsageAtomic(ctx, p, []map[string]any{{"id": "tampered", "ts": float64(1)}})
	}
	_, err := domain.Append(context.Background(), makeEntry("b", "chat", "success", 200), WriteMeta{}, Actor{ID: "admin"})
	if err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("read-back error = %v", err)
	}
	if got := domain.Generation(); got != 0 {
		t.Fatalf("generation advanced on read-back mismatch: %d", got)
	}
	if got := mustReadUsageItems(t, path); len(got) != 1 || got[0]["id"] != "a" {
		t.Fatalf("snapshot not restored: %+v", got)
	}
}

// TestAppendRestoreFailureFailClosed 验证恢复失败后仓库进入 unavailable，后续写全部拒绝。
func TestAppendRestoreFailureFailClosed(t *testing.T) {
	t.Parallel()
	domain, path := newUsageDomain(t, `[{"id":"a","ts":100,"trace_id":"tr-a","channel":"test","account_id":"acc1","action":"image","result":"success"}]`)
	domain.writeFn = func(ctx context.Context, p string, items []map[string]any) error {
		return errors.New("injected write failure")
	}
	// 让恢复也失败：把目标路径替换成目录，恢复时 remove/write 都会失败。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.Append(context.Background(), makeEntry("b", "chat", "success", 200), WriteMeta{}, Actor{ID: "admin"}); err == nil {
		t.Fatal("expected write failure")
	}
	_, err := domain.Append(context.Background(), makeEntry("b", "chat", "success", 200), WriteMeta{}, Actor{ID: "admin"})
	var unavailable *UsageUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected unavailable after restore failure, got %T: %v", err, err)
	}
}

func TestAppendContextCancellation(t *testing.T) {
	t.Parallel()
	domain, path := newUsageDomain(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := domain.Append(ctx, makeEntry("a", "chat", "success", 100), WriteMeta{}, Actor{ID: "admin"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context canceled, got %T: %v", err, err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("cancel must not modify file")
	}
}

// TestAppendConcurrentSerializesWrites 验证并发 append 由唯一 mutex 串行，且每次写都
// 原子推进 generation，最终文件内容与总写入数一致。
func TestAppendConcurrentSerializesWrites(t *testing.T) {
	t.Parallel()
	domain, path := newUsageDomain(t, "")

	var wg sync.WaitGroup
	errs := make([]error, 5)
	for worker := 0; worker < 5; worker++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := w; i < 20; i += 5 {
				id := fmt.Sprintf("id-%02d", i)
				_, errs[w] = domain.Append(context.Background(), makeEntry(id, "chat", "success", float64(1000+i)), WriteMeta{}, Actor{ID: fmt.Sprintf("admin-%d", w)})
				if errs[w] != nil {
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d error: %v", i, err)
		}
	}
	if got := domain.Generation(); got != 20 {
		t.Fatalf("generation = %d, want 20", got)
	}
	if items := mustReadUsageItems(t, path); len(items) != 20 {
		t.Fatalf("items = %d, want 20", len(items))
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("expected backup: %v", err)
	}
}

// TestAppendAuditEventRedactedScalars 验证已提交 append 触发一次脱敏审计事件，且不携带
// raw note / credential 明文。
func TestAppendAuditEventRedactedScalars(t *testing.T) {
	t.Parallel()
	domain, _ := newUsageDomain(t, "")
	var got *AuditEvent
	domain.SetAuditFunc(func(ev AuditEvent) { got = &ev })
	entry := makeEntry("a", "chat", "success", 100)
	entry.Note = "Bearer sk-live-secret-token"
	entry.Extra = map[string]any{"internal": "sk-live-secret-token"}
	if _, err := domain.Append(context.Background(), entry, WriteMeta{}, Actor{ID: "admin", RequestID: "req-1", TraceID: "tr-1"}); err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("expected audit event")
	}
	if got.Action != "append_usage" || got.Count != 1 || got.Generation != 1 || got.Actor != "admin" {
		t.Fatalf("audit = %+v", got)
	}
	if got.RequestID != "req-1" || got.TraceID != "tr-1" || got.SnapshotID == "" {
		t.Fatalf("audit correlation = %+v", got)
	}
	// fingerprint 是 SHA-256 hex 摘要，绝不可能包含 "secret"/"token" 明文。
	if strings.Contains(got.Fingerprint, "secret") || strings.Contains(got.Fingerprint, "token") {
		t.Fatalf("fingerprint leaked credential: %q", got.Fingerprint)
	}
	// 持久化的 note 也必须已脱敏。
	items := mustReadUsageItems(t, domain.path)
	if strings.Contains(asString(items[0]["note"]), "sk-live-secret") {
		t.Fatalf("note not redacted on disk: %q", items[0]["note"])
	}
}

// TestRunRetentionAggregatesExpiredDetailsPythonShape 验证 retention 先对过期明细做日
// 聚合落库（Python 形状：daily-agg trace_id、+12h ts、cost.day/count/credits/quota、
// note=daily_aggregate），再删除过期明细，聚合行永久保留。
func TestRunRetentionAggregatesExpiredDetailsPythonShape(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	oldDay := now.AddDate(0, 0, -40)
	recent := now.AddDate(0, 0, -5)
	oldTS := float64(oldDay.Unix())
	recentTS := float64(recent.Unix())
	initial := fmt.Sprintf(`[
		{"id":"old-1","ts":%d,"trace_id":"tr-o1","channel":"test","account_id":"acc1","action":"image","result":"success","cost":{"credits":1.5,"quota":2}},
		{"id":"old-2","ts":%d,"trace_id":"tr-o2","channel":"test","account_id":"acc1","action":"image","result":"success","cost":{"credits":0.5,"quota":1}},
		{"id":"old-3","ts":%d,"trace_id":"tr-o3","channel":"test","account_id":"acc1","action":"chat","result":"failed","cost":{"credits":3,"quota":0}},
		{"id":"recent","ts":%d,"trace_id":"tr-r","channel":"test","account_id":"acc1","action":"image","result":"success","cost":{"credits":9,"quota":9}}
	]`, int64(oldTS), int64(oldTS), int64(oldTS), int64(recentTS))
	domain, path := newUsageDomain(t, initial)

	result, err := domain.RunRetention(context.Background(), 0, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.RetentionDays != DefaultRetentionDays {
		t.Fatalf("retention days = %d", result.RetentionDays)
	}
	if result.AggregateRowsWritten != 2 {
		t.Fatalf("aggregate rows = %d", result.AggregateRowsWritten)
	}
	if result.Deleted != 3 {
		t.Fatalf("deleted = %d", result.Deleted)
	}
	if result.Generation != 1 {
		t.Fatalf("generation = %d", result.Generation)
	}
	items := mustReadUsageItems(t, path)
	if len(items) != 3 {
		t.Fatalf("items = %+v", items)
	}
	dayKey := oldDay.Format("2006-01-02")
	dayStart := float64(startOfDayUTC(oldTS).Unix())
	var chatAgg, imageAgg, recentItem map[string]any
	for _, item := range items {
		switch asString(item["trace_id"]) {
		case "daily-agg:" + dayKey + ":test:acc1:chat:failed":
			chatAgg = item
		case "daily-agg:" + dayKey + ":test:acc1:image:success":
			imageAgg = item
		case "tr-r":
			recentItem = item
		default:
			t.Fatalf("unexpected item: %+v", item)
		}
	}
	if chatAgg == nil || imageAgg == nil || recentItem == nil {
		t.Fatalf("missing expected rows: chat=%v image=%v recent=%v", chatAgg != nil, imageAgg != nil, recentItem != nil)
	}
	// 聚合行 Python 形状。
	for _, agg := range []map[string]any{chatAgg, imageAgg} {
		if asString(agg["note"]) != DailyAggregateNote {
			t.Fatalf("aggregate note = %q", agg["note"])
		}
		cost, ok := agg["cost"].(map[string]any)
		if !ok {
			t.Fatalf("aggregate cost missing: %+v", agg)
		}
		if cost["aggregated"] != true {
			t.Fatalf("aggregate cost aggregated = %v", cost["aggregated"])
		}
		if asString(cost["day"]) != dayKey {
			t.Fatalf("aggregate cost day = %v", cost["day"])
		}
		if usageFloat(agg["ts"]) != dayStart+12*3600 {
			t.Fatalf("aggregate ts = %v, want %v", agg["ts"], dayStart+12*3600)
		}
		if _, hasExtra := agg["extra"]; hasExtra {
			t.Fatalf("aggregate must not carry extra: %+v", agg)
		}
	}
	// image/success 聚合 count=2、credits=2.0、quota=3。
	if cost := imageAgg["cost"].(map[string]any); usageFloat(cost["count"]) != 2 || usageFloat(cost["credits"]) != 2 || usageFloat(cost["quota"]) != 3 {
		t.Fatalf("image aggregate cost = %+v", cost)
	}
	// chat/failed 聚合 count=1、credits=3、quota=0。
	if cost := chatAgg["cost"].(map[string]any); usageFloat(cost["count"]) != 1 || usageFloat(cost["credits"]) != 3 || usageFloat(cost["quota"]) != 0 {
		t.Fatalf("chat aggregate cost = %+v", cost)
	}
	// 未过期明细原样保留。
	if recentItem["id"] != "recent" || usageFloat(recentItem["ts"]) != recentTS {
		t.Fatalf("recent item = %+v", recentItem)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("expected backup: %v", err)
	}
}

// TestRunRetentionNoopWhenNothingExpired 验证无过期明细/无新聚合时是纯 no-op：不写盘、
// 不推进 generation、不创建 idempotency record。
func TestRunRetentionNoopWhenNothingExpired(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	recent := now.AddDate(0, 0, -2)
	initial := fmt.Sprintf(`[{"id":"r","ts":%d,"trace_id":"tr-r","channel":"test","account_id":"acc1","action":"image","result":"success"}]`, int64(recent.Unix()))
	domain, path := newUsageDomain(t, initial)

	result, err := domain.RunRetention(context.Background(), 0, WriteMeta{IdempotencyKey: "key-noop"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Deleted != 0 || result.AggregateRowsWritten != 0 || result.Generation != 0 {
		t.Fatalf("noop result = %+v", result)
	}
	items := mustReadUsageItems(t, path)
	if len(items) != 1 {
		t.Fatalf("noop must not change items: %+v", items)
	}

	// noop 不得占用 idempotency key：随后用同一 key 做一次真实 retention 应当正常
	// 写入（非 replay、generation 继续推进），而不是被 noop 的 key 拦截。
	old := now.AddDate(0, 0, -40)
	if _, err := domain.Append(context.Background(), makeEntry("old", "image", "success", float64(old.Unix())), WriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	if got := domain.Generation(); got != 1 {
		t.Fatalf("generation after append = %d, want 1", got)
	}
	real, err := domain.RunRetention(context.Background(), 0, WriteMeta{IdempotencyKey: "key-noop"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("key must not be consumed by noop: %v", err)
	}
	if real.Idempotent || real.Generation != 2 || real.AggregateRowsWritten != 1 || real.Deleted != 1 {
		t.Fatalf("real retention after noop = %+v", real)
	}
	// 再次同 key 调用 → 幂等重放。
	replay, err := domain.RunRetention(context.Background(), 0, WriteMeta{IdempotencyKey: "key-noop"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !replay.Idempotent || replay.Generation != 2 {
		t.Fatalf("replay after real retention = %+v", replay)
	}
}

// TestRunRetentionKeepsExistingAggregates 验证已有聚合行在 retention 后永久保留，不被
// 当作过期明细删除。
func TestRunRetentionKeepsExistingAggregates(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -60)
	aggTS := float64(old.Add(12 * time.Hour).Unix())
	initial := fmt.Sprintf(`[
		{"id":"detail-old","ts":%d,"trace_id":"tr-o","channel":"test","account_id":"acc1","action":"image","result":"success"},
		{"id":"agg-old","ts":%d,"trace_id":"daily-agg:%s:test:acc1:image:success","channel":"test","account_id":"acc1","action":"image","result":"success","note":"daily_aggregate","cost":{"aggregated":true,"count":5,"credits":10,"quota":20,"day":"%s"}}
	]`, int64(old.Unix()), int64(aggTS), old.Format("2006-01-02"), old.Format("2006-01-02"))
	domain, path := newUsageDomain(t, initial)

	result, err := domain.RunRetention(context.Background(), 0, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	// 过期明细被删除（聚合或删），但聚合行保留。
	if result.Deleted < 1 {
		t.Fatalf("expected at least 1 detail deleted, got %d", result.Deleted)
	}
	items := mustReadUsageItems(t, path)
	foundAgg := false
	for _, item := range items {
		if storage.IsAggregateRow(item) && asString(item["id"]) == "agg-old" {
			foundAgg = true
		}
	}
	if !foundAgg {
		t.Fatalf("existing aggregate row must be preserved: %+v", items)
	}
}

// TestRunRetentionIdempotentReplay 验证 retention 幂等重放返回同一结果，不写盘。
func TestRunRetentionIdempotentReplay(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -40)
	initial := fmt.Sprintf(`[{"id":"o","ts":%d,"trace_id":"tr-o","channel":"test","account_id":"acc1","action":"image","result":"success","cost":{"credits":1,"quota":2}}]`, int64(old.Unix()))
	domain, path := newUsageDomain(t, initial)
	body := WriteMeta{IdempotencyKey: "idem-ret"}

	first, err := domain.RunRetention(context.Background(), 0, body, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Idempotent || first.AggregateRowsWritten != 1 || first.Generation != 1 {
		t.Fatalf("first = %+v", first)
	}
	replay, err := domain.RunRetention(context.Background(), 0, body, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !replay.Idempotent || replay.Generation != first.Generation || replay.AggregateRowsWritten != 1 {
		t.Fatalf("replay = %+v", replay)
	}
	if replay.CurrentGeneration != 1 {
		t.Fatalf("replay current = %d", replay.CurrentGeneration)
	}
	if items := mustReadUsageItems(t, path); len(items) != 1 {
		t.Fatalf("replay must not write: %+v", items)
	}
}

// TestQueryFiltersNewestFirst 验证 Query 严格读已提交视图并按 account/trace/channel/
// operation/time 过滤，newest-first。
func TestQueryFiltersNewestFirst(t *testing.T) {
	t.Parallel()
	initial := `[
		{"id":"a","ts":100,"trace_id":"tr-a","channel":"c1","account_id":"acc1","action":"image","result":"success"},
		{"id":"b","ts":300,"trace_id":"tr-b","channel":"c2","account_id":"acc2","action":"chat","result":"failed"},
		{"id":"c","ts":200,"trace_id":"tr-c","channel":"c1","account_id":"acc1","action":"chat","result":"success"}
	]`
	domain, _ := newUsageDomain(t, initial)

	items, err := domain.Query(context.Background(), storage.UsageQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("items = %+v", items)
	}
	if items[0]["id"] != "b" || items[1]["id"] != "c" || items[2]["id"] != "a" {
		t.Fatalf("not newest-first: %+v", items)
	}
	byAccount, err := domain.Query(context.Background(), storage.UsageQuery{AccountID: "acc1", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(byAccount) != 2 || byAccount[0]["id"] != "c" {
		t.Fatalf("account filter = %+v", byAccount)
	}
	byOperation, err := domain.Query(context.Background(), storage.UsageQuery{Operation: "chat", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(byOperation) != 2 {
		t.Fatalf("operation filter = %+v", byOperation)
	}
	from := 200.0
	byTime, err := domain.Query(context.Background(), storage.UsageQuery{From: &from, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(byTime) != 2 {
		t.Fatalf("time filter = %+v", byTime)
	}
}

// TestStrictReadFallsBackToBackupAndFailClosed 验证主文件损坏走 `.bak`，两者均坏时
// fail-closed（unavailable），绝不把损坏数据当空列表覆盖。
func TestStrictReadFallsBackToBackupAndFailClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "channel_usage.json")
	valid := `[{"id":"a","ts":100,"trace_id":"tr-a","channel":"test","account_id":"acc1","action":"image","result":"success"}]`
	// 主文件损坏，`.bak` 有效 → Query 从 `.bak` 恢复。
	if err := os.WriteFile(path, []byte("{oops"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".bak", []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	domain := NewUsageDomain(path)
	items, err := domain.Query(context.Background(), storage.UsageQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0]["id"] != "a" {
		t.Fatalf("backup recovery = %+v", items)
	}

	// 主文件与 `.bak` 均损坏 → fail-closed unavailable（读也拒绝）。
	corruptPath := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{oops"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(corruptPath+".bak", []byte("[not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	corruptDomain := NewUsageDomain(corruptPath)
	_, err = corruptDomain.Query(context.Background(), storage.UsageQuery{Limit: 10})
	var unavailable *UsageUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected unavailable, got %T: %v", err, err)
	}
}

// TestRunRetentionContextCancellation 验证取消的 retention 不写盘。
func TestRunRetentionContextCancellation(t *testing.T) {
	t.Parallel()
	domain, path := newUsageDomain(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := domain.RunRetention(ctx, 0, WriteMeta{}, Actor{ID: "admin"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context canceled, got %T: %v", err, err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("cancel must not modify file")
	}
}

// TestCapUsagePreservesAggregatesAndTruncatesOldest 验证 cap 保留聚合行、截断最老明细。
func TestCapUsagePreservesAggregatesAndTruncatesOldest(t *testing.T) {
	t.Parallel()
	items := []map[string]any{}
	for i := 0; i < 20; i++ {
		items = append(items, map[string]any{"id": fmt.Sprintf("detail-%02d", i), "ts": float64(100 + i)})
	}
	items = append(items,
		map[string]any{"id": "agg-1", "note": "daily_aggregate", "ts": float64(99999)},
		map[string]any{"id": "agg-2", "cost": map[string]any{"aggregated": true}, "ts": float64(99999)},
	)
	capped := capUsageItems(items, 5)
	if len(capped) != 5 {
		t.Fatalf("capped len = %d", len(capped))
	}
	if asString(capped[0]["id"]) != "agg-1" || asString(capped[1]["id"]) != "agg-2" {
		t.Fatalf("aggregates not preserved first: %+v", capped)
	}
	// 剩余 3 个是最新的明细。
	if asString(capped[2]["id"]) != "detail-17" || asString(capped[3]["id"]) != "detail-18" || asString(capped[4]["id"]) != "detail-19" {
		t.Fatalf("oldest not truncated: %+v", capped)
	}
}

// TestAggregateTraceIDStable 验证 daily-agg trace_id 稳定且与 Python 格式一致。
func TestAggregateTraceIDStable(t *testing.T) {
	t.Parallel()
	row := AggregateRow{Channel: "c1", AccountID: "a1", Action: "image", Result: "success"}
	got := aggregateTraceID("2026-08-28", row)
	want := "daily-agg:2026-08-28:c1:a1:image:success"
	if got != want {
		t.Fatalf("trace_id = %q, want %q", got, want)
	}
}

// TestGenerationStartsAtZero 验证新域 generation 从 0 开始（nil 安全）。
func TestGenerationStartsAtZero(t *testing.T) {
	t.Parallel()
	if got := (*UsageDomain)(nil).Generation(); got != 0 {
		t.Fatalf("nil generation = %d", got)
	}
	domain, _ := newUsageDomain(t, "")
	if got := domain.Generation(); got != 0 {
		t.Fatalf("fresh generation = %d", got)
	}
}

// TestRunRetentionPreservesAPIKeyHistoricalUsageAttribution 验证超过默认保留期归档修剪明细后，
// 不同 API Key 的历史调用统计完整保留（1/1 归档后仍为 1/1，绝不归零），且按渠道/账号统计不重复计数，
// 旧格式无 api_key_id 的历史聚合行仍平滑兼容。
func TestRunRetentionPreservesAPIKeyHistoricalUsageAttribution(t *testing.T) {
	t.Parallel()

	t.Run("two API keys remain 1/1 before and after retention pruning", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		oldDay := now.AddDate(0, 0, -40)
		oldTS := float64(oldDay.Unix())

		domain, path := newUsageDomain(t, "")
		entryA := Entry{
			ID:        "img-key-a-1",
			TS:        oldTS,
			TraceID:   "tr-key-a-1",
			Channel:   "chatgpt",
			AccountID: "acc-1",
			Action:    ActionImage,
			Model:     "gpt-image-1",
			Result:    ResultSuccess,
			Cost:      Cost{Credits: 2, Quota: 1},
			Extra: map[string]any{
				"caller_kind": "api_key",
				"api_key_id":  "key-alpha",
			},
		}
		entryB := Entry{
			ID:        "img-key-b-1",
			TS:        oldTS + 60,
			TraceID:   "tr-key-b-1",
			Channel:   "chatgpt",
			AccountID: "acc-1",
			Action:    ActionImage,
			Model:     "gpt-image-1",
			Result:    ResultSuccess,
			Cost:      Cost{Credits: 3, Quota: 1},
			Extra: map[string]any{
				"caller_kind": "api_key",
				"api_key_id":  "key-beta",
			},
		}
		if _, err := domain.Append(context.Background(), entryA, WriteMeta{}, Actor{ID: "key-alpha"}); err != nil {
			t.Fatal(err)
		}
		if _, err := domain.Append(context.Background(), entryB, WriteMeta{}, Actor{ID: "key-beta"}); err != nil {
			t.Fatal(err)
		}

		before, err := domain.SummarizeByAPIKey(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if before["key-alpha"].TotalCalls != 1 || before["key-alpha"].SuccessCalls != 1 || before["key-alpha"].Credits != 2 || before["key-alpha"].Quota != 1 {
			t.Fatalf("before retention key-alpha = %+v, want 1/1 credits=2 quota=1", before["key-alpha"])
		}
		if before["key-beta"].TotalCalls != 1 || before["key-beta"].SuccessCalls != 1 || before["key-beta"].Credits != 3 || before["key-beta"].Quota != 1 {
			t.Fatalf("before retention key-beta = %+v, want 1/1 credits=3 quota=1", before["key-beta"])
		}

		ret, err := domain.RunRetention(context.Background(), DefaultRetentionDays, WriteMeta{}, Actor{ID: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		if ret.Deleted != 2 || ret.AggregateRowsWritten != 2 {
			t.Fatalf("retention result = %+v, want deleted=2 aggregate_rows_written=2", ret)
		}

		// 磁盘明细已被修剪，只剩下 2 条带 api_key_id 与 caller_kind 的日聚合行。
		persisted := mustReadUsageItems(t, path)
		if len(persisted) != 2 {
			t.Fatalf("persisted rows = %d, want 2: %+v", len(persisted), persisted)
		}
		for _, row := range persisted {
			if !storage.IsAggregateRow(row) {
				t.Fatalf("expected aggregate row only after pruning, got %+v", row)
			}
			extra, _ := row["extra"].(map[string]any)
			if asString(extra["caller_kind"]) != "api_key" || asString(extra["api_key_id"]) == "" || usageFloat(extra["count"]) != 1 {
				t.Fatalf("aggregate row missing attribution or count in extra: %+v", row)
			}
		}

		after, err := domain.SummarizeByAPIKey(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if after["key-alpha"].TotalCalls != 1 || after["key-alpha"].SuccessCalls != 1 || after["key-alpha"].Credits != 2 || after["key-alpha"].Quota != 1 {
			t.Fatalf("after retention key-alpha = %+v, want 1/1 credits=2 quota=1", after["key-alpha"])
		}
		if after["key-beta"].TotalCalls != 1 || after["key-beta"].SuccessCalls != 1 || after["key-beta"].Credits != 3 || after["key-beta"].Quota != 1 {
			t.Fatalf("after retention key-beta = %+v, want 1/1 credits=3 quota=1", after["key-beta"])
		}

		// 再次执行 retention 保持幂等，不重复写入聚合行，统计不变。
		again, err := domain.RunRetention(context.Background(), DefaultRetentionDays, WriteMeta{}, Actor{ID: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		if again.AggregateRowsWritten != 0 || again.Deleted != 0 {
			t.Fatalf("second retention must be noop, got %+v", again)
		}
	})

	t.Run("multi-call attribution and channel/account summary stay consistent with legacy aggregates", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		oldDay := now.AddDate(0, 0, -45)
		veryOldDay := now.AddDate(0, 0, -90)
		oldTS := int64(oldDay.Unix())
		veryOldTS := int64(veryOldDay.Unix())
		veryOldKey := veryOldDay.Format("2006-01-02")

		// 混入：旧格式不带 api_key_id / extra 的历史聚合行（count=5）、两把不同 API Key（含多次调用与顶层 api_key_id 形态）以及管理员诊断调用。
		initial := fmt.Sprintf(`[
			{"id":"legacy-agg","ts":%d,"trace_id":"daily-agg:%s:chatgpt:acc-1:image:success","channel":"chatgpt","account_id":"acc-1","action":"image","result":"success","note":"daily_aggregate","cost":{"aggregated":true,"count":5,"credits":10,"quota":5,"day":"%s"}},
			{"id":"k1-s1","ts":%d,"trace_id":"tr-1","channel":"chatgpt","account_id":"acc-1","action":"image","result":"success","cost":{"credits":1.5,"quota":1},"extra":{"caller_kind":"api_key","api_key_id":"key-1"}},
			{"id":"k1-s2","ts":%d,"trace_id":"tr-2","channel":"chatgpt","account_id":"acc-1","action":"image","result":"success","cost":{"credits":2.5,"quota":2},"api_key_id":"key-1"},
			{"id":"k1-f1","ts":%d,"trace_id":"tr-3","channel":"chatgpt","account_id":"acc-1","action":"image","result":"failed","cost":{"credits":0,"quota":0},"extra":{"source":"api_key","api_key_id":"key-1"}},
			{"id":"k2-s1","ts":%d,"trace_id":"tr-4","channel":"chatgpt","account_id":"acc-1","action":"image","result":"success","cost":{"credits":4,"quota":1},"extra":{"caller_kind":"api_key","api_key_id":"key-2"}},
			{"id":"diag-1","ts":%d,"trace_id":"tr-5","channel":"chatgpt","account_id":"acc-1","action":"image","result":"success","cost":{"credits":1,"quota":1},"extra":{"caller_kind":"admin_diagnostic"}}
		]`, veryOldTS, veryOldKey, veryOldKey, oldTS, oldTS+10, oldTS+20, oldTS+30, oldTS+40)

		domain, _ := newUsageDomain(t, initial)

		beforeKeys, err := domain.SummarizeByAPIKey(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		beforeCA, err := domain.SummarizeByChannelAccount(context.Background())
		if err != nil {
			t.Fatal(err)
		}

		ret, err := domain.RunRetention(context.Background(), DefaultRetentionDays, WriteMeta{}, Actor{ID: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		if ret.Deleted != 5 || ret.AggregateRowsWritten != 4 {
			t.Fatalf("retention = %+v, want deleted=5 aggregate_rows_written=4", ret)
		}

		afterKeys, err := domain.SummarizeByAPIKey(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		afterCA, err := domain.SummarizeByChannelAccount(context.Background())
		if err != nil {
			t.Fatal(err)
		}

		if beforeKeys["key-1"] != afterKeys["key-1"] ||
			afterKeys["key-1"].TotalCalls != 3 || afterKeys["key-1"].SuccessCalls != 2 || afterKeys["key-1"].FailedCalls != 1 ||
			afterKeys["key-1"].Credits != 4 || afterKeys["key-1"].Quota != 3 {
			t.Fatalf("key-1 summary drifted: before=%+v after=%+v", beforeKeys["key-1"], afterKeys["key-1"])
		}
		if beforeKeys["key-2"] != afterKeys["key-2"] ||
			afterKeys["key-2"].TotalCalls != 1 || afterKeys["key-2"].SuccessCalls != 1 ||
			afterKeys["key-2"].Credits != 4 || afterKeys["key-2"].Quota != 1 {
			t.Fatalf("key-2 summary drifted: before=%+v after=%+v", beforeKeys["key-2"], afterKeys["key-2"])
		}
		if len(afterKeys) != 2 {
			t.Fatalf("admin_diagnostic or legacy aggregate leaked into API key summary: %+v", afterKeys)
		}

		// 按渠道+账号统计归档前后完全守恒（5 旧聚合 + 5 新增 = 10 total, 9 success, 1 failed, credits=19, quota=10）。
		caBefore := beforeCA["chatgpt:acc-1"]
		caAfter := afterCA["chatgpt:acc-1"]
		if caBefore != caAfter || caAfter.TotalCalls != 10 || caAfter.SuccessCalls != 9 || caAfter.FailedCalls != 1 || caAfter.Credits != 19 || caAfter.Quota != 10 {
			t.Fatalf("channel/account summary drifted: before=%+v after=%+v", caBefore, caAfter)
		}
	})
}

package usage

import (
	"strings"
	"testing"
	"time"
)

func TestNormalizeRejectsInvalidAndFillsDefaults(t *testing.T) {
	t.Parallel()
	if _, ok := Normalize(Entry{Channel: "firefly", AccountID: "a", Action: "image", Result: "success"}, 1); ok {
		t.Fatal("missing trace_id")
	}
	if _, ok := Normalize(Entry{TraceID: "t", Channel: "firefly", AccountID: "a", Action: "nope", Result: "success"}, 1); ok {
		t.Fatal("unknown action")
	}
	if _, ok := Normalize(Entry{TraceID: "t", Channel: "firefly", AccountID: "a", Action: "image", Result: "weird"}, 1); ok {
		t.Fatal("unknown result")
	}
	got, ok := Normalize(Entry{
		TraceID:   " t1 ",
		Channel:   "firefly",
		AccountID: "acc-1",
		Action:    "IMAGE",
		Result:    "SUCCESS",
		Cost:      Cost{Credits: 2},
	}, 99)
	if !ok || got.ID == "" || got.TS != 99 || got.Action != ActionImage || got.Result != ResultSuccess {
		t.Fatalf("normalized = %+v ok=%v", got, ok)
	}
}

func TestLedgerQueryNewestFirstAndLimitCap(t *testing.T) {
	t.Parallel()
	ledger := NewLedger()
	mustAppend(t, ledger, Entry{TS: 1, TraceID: "old", Channel: "chatgpt", AccountID: "a1", Action: ActionChat, Result: ResultSuccess})
	mustAppend(t, ledger, Entry{TS: 3, TraceID: "new", Channel: "firefly", AccountID: "a2", Action: ActionImage, Result: ResultSuccess, Cost: Cost{Credits: 1}, UpstreamID: "job-1"})
	mustAppend(t, ledger, Entry{TS: 2, TraceID: "mid", Channel: "firefly", AccountID: "a2", Action: ActionEdit, Result: ResultFailed})

	got := ledger.Query(Query{Limit: 10})
	if len(got) != 3 || got[0].TraceID != "new" || got[1].TraceID != "mid" || got[2].TraceID != "old" {
		t.Fatalf("newest-first = %#v", traces(got))
	}
	got = ledger.Query(Query{Channel: "firefly", AccountID: "a2", Limit: 1})
	if len(got) != 1 || got[0].TraceID != "new" || got[0].UpstreamID != "job-1" {
		t.Fatalf("filtered cap = %+v", got)
	}
	got = ledger.Query(Query{Limit: 5000})
	if len(got) != 3 {
		t.Fatalf("max 1000 still returns 3, got %d", len(got))
	}

	many := NewLedger()
	for i := 0; i < 1005; i++ {
		mustAppend(t, many, Entry{
			TS:        float64(i + 1),
			TraceID:   "t",
			Channel:   "firefly",
			AccountID: "a",
			Action:    ActionImage,
			Result:    ResultSuccess,
		})
	}
	if got := many.Query(Query{Limit: 5000}); len(got) != MaxQueryLimit {
		t.Fatalf("hard cap = %d", len(got))
	}
}

func TestLedgerAggregateAndRetentionPreserveDailyRows(t *testing.T) {
	t.Parallel()
	ledger := NewLedger()
	mustAppend(t, ledger, Entry{TS: 10, TraceID: "t1", Channel: "firefly", AccountID: "a1", Action: ActionImage, Result: ResultSuccess, Cost: Cost{Credits: 2, Quota: 1}})
	mustAppend(t, ledger, Entry{TS: 20, TraceID: "t2", Channel: "firefly", AccountID: "a1", Action: ActionImage, Result: ResultSuccess, Cost: Cost{Credits: 3}})
	mustAppend(t, ledger, Entry{TS: 30, TraceID: "t3", Channel: "firefly", AccountID: "a1", Action: ActionVideo, Result: ResultFailed, Cost: Cost{Credits: 9}})
	mustAppend(t, ledger, Entry{TS: 40, TraceID: "t4", Channel: "chatgpt", AccountID: "a2", Action: ActionChat, Result: ResultSuccess, Cost: Cost{Quota: 1}})
	mustAppend(t, ledger, Entry{TS: 5, TraceID: "old", Channel: "firefly", AccountID: "a1", Action: ActionImage, Result: ResultSuccess, Cost: Cost{Credits: 1}})

	rows := ledger.AggregateDaily(10, 40)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Action != ActionImage || rows[0].Count != 2 || rows[0].Credits != 5 || rows[0].Quota != 1 {
		t.Fatalf("image bucket = %+v", rows[0])
	}
	if rows[1].Action != ActionVideo || rows[1].Count != 1 || rows[1].Credits != 9 {
		t.Fatalf("video bucket = %+v", rows[1])
	}

	agg := rows[0].AsEntry(10)
	if !agg.IsAggregate() {
		t.Fatal("aggregate marker")
	}
	if _, ok := ledger.Append(agg); !ok {
		t.Fatal("append aggregate")
	}
	if deleted := ledger.Retain(15); deleted != 2 {
		t.Fatalf("deleted details = %d", deleted)
	}
	kept := ledger.All()
	if len(kept) != 4 {
		t.Fatalf("kept = %d %+v", len(kept), traces(kept))
	}
	var sawAgg bool
	for _, item := range kept {
		if item.IsAggregate() {
			sawAgg = true
			if item.TS != 10 {
				t.Fatalf("aggregate dropped by retention: %+v", item)
			}
		}
	}
	if !sawAgg {
		t.Fatal("retention dropped aggregate")
	}

	capped := Cap(append(kept, Entry{TS: 90, TraceID: "fresh", Channel: "firefly", AccountID: "z", Action: ActionImage, Result: ResultSuccess, ID: "fresh"}), 2)
	var aggCount, detailCount int
	for _, item := range capped {
		if item.IsAggregate() {
			aggCount++
		} else {
			detailCount++
		}
	}
	if aggCount != 1 || detailCount != 1 {
		t.Fatalf("cap must keep aggregate then newest details: agg=%d detail=%d", aggCount, detailCount)
	}
}

func TestLedgerDoesNotWriteFiles(t *testing.T) {
	t.Parallel()
	ledger := NewLedger().WithClock(func() time.Time { return time.Unix(100, 0).UTC() })
	if _, ok := ledger.Append(Entry{TraceID: "t", Channel: "firefly", AccountID: "a", Action: ActionCircuit, Result: ResultOpen}); !ok {
		t.Fatal("circuit open")
	}
	if len(ledger.Query(Query{Limit: 10})) != 1 {
		t.Fatal("memory query")
	}
}

func TestNormalizeRedactsNoteAndSanitizesExtra(t *testing.T) {
	t.Parallel()
	got, ok := Normalize(Entry{
		TraceID:   "trace-secret",
		Channel:   "firefly",
		AccountID: "acc-1",
		Action:    ActionImage,
		Result:    ResultFailed,
		Note:      "Authorization: Bearer abcdefsecret data:image/png;base64," + strings.Repeat("B", 64),
		Extra: map[string]any{
			"token":    "abcdefghijklmnopqrstuvwxyz",
			"b64_json": strings.Repeat("A", 80) + "==",
			"prompt":   "data:image/png;base64," + strings.Repeat("B", 64),
		},
	}, 1)
	if !ok {
		t.Fatal("normalize")
	}
	if strings.Contains(got.Note, "abcdefsecret") || strings.Contains(got.Note, strings.Repeat("B", 64)) {
		t.Fatalf("note leaked secret/base64: %q", got.Note)
	}
	if !strings.Contains(got.Note, "[REDACTED]") && !strings.Contains(got.Note, "base64 len=") {
		t.Fatalf("note missing sanitization: %q", got.Note)
	}
	if !strings.Contains(got.Note, "[REDACTED]") {
		t.Fatalf("note missing redaction: %q", got.Note)
	}
	if token, _ := got.Extra["token"].(string); strings.Contains(token, "klmnopqrstuvwxyz") {
		t.Fatalf("extra token leaked: %#v", got.Extra["token"])
	}
	if b64, _ := got.Extra["b64_json"].(string); strings.Contains(b64, strings.Repeat("A", 80)) {
		t.Fatalf("extra b64 leaked: %#v", got.Extra["b64_json"])
	}
	if prompt, _ := got.Extra["prompt"].(string); strings.Contains(prompt, strings.Repeat("B", 64)) {
		t.Fatalf("extra data url leaked: %#v", got.Extra["prompt"])
	}

	bare := strings.Repeat("/v7+", 16)
	masked, ok := Normalize(Entry{TraceID: "b64", Channel: "firefly", AccountID: "a", Action: ActionImage, Result: ResultFailed, Note: bare}, 1)
	if !ok {
		t.Fatal("bare note")
	}
	if strings.Contains(masked.Note, bare) {
		t.Fatalf("bare base64 leaked: %q", masked.Note)
	}

	agg, ok := Normalize(Entry{
		TraceID:   "agg",
		Channel:   "firefly",
		AccountID: "a",
		Action:    ActionImage,
		Result:    ResultSuccess,
		Note:      DailyAggregateNote,
	}, 1)
	if !ok || agg.Note != DailyAggregateNote {
		t.Fatalf("aggregate note must stay: %+v", agg)
	}
}

func TestLedgerQueryFiltersByOperation(t *testing.T) {
	t.Parallel()
	ledger := NewLedger()
	mustAppend(t, ledger, Entry{TS: 1, TraceID: "t1", Channel: "chatgpt", AccountID: "a1", Action: ActionChat, Result: ResultSuccess})
	mustAppend(t, ledger, Entry{TS: 2, TraceID: "t2", Channel: "firefly", AccountID: "a2", Action: ActionImage, Result: ResultSuccess})
	mustAppend(t, ledger, Entry{TS: 3, TraceID: "t3", Channel: "firefly", AccountID: "a2", Action: ActionEdit, Result: ResultFailed})

	if got := ledger.Query(Query{Operation: ActionChat, Limit: 10}); len(got) != 1 || got[0].TraceID != "t1" {
		t.Fatalf("operation=chat = %+v", got)
	}
	if got := ledger.Query(Query{Operation: ActionImage, Limit: 10}); len(got) != 1 || got[0].TraceID != "t2" {
		t.Fatalf("operation=image = %+v", got)
	}
	if got := ledger.Query(Query{Operation: "nope", Limit: 10}); len(got) != 0 {
		t.Fatalf("unknown operation = %+v", got)
	}
	if !Matches(ledger.All()[0], Query{Operation: ActionChat, Limit: 10}) {
		t.Fatal("Matches with operation")
	}
}

func mustAppend(t *testing.T, ledger *Ledger, entry Entry) {
	t.Helper()
	if _, ok := ledger.Append(entry); !ok {
		t.Fatalf("append rejected: %+v", entry)
	}
}

func TestCapKeepsNewestDetailsAfterSorting(t *testing.T) {
	t.Parallel()
	items := []Entry{
		{ID: "old", TS: 1, TraceID: "t", Channel: "firefly", AccountID: "a", Action: ActionImage, Result: ResultSuccess},
		{ID: "agg", TS: 0, TraceID: "aggregate", Channel: "firefly", AccountID: "a", Action: ActionImage, Result: ResultSuccess, Note: DailyAggregateNote},
		{ID: "newest", TS: 9, TraceID: "t", Channel: "firefly", AccountID: "a", Action: ActionImage, Result: ResultSuccess},
		{ID: "mid", TS: 5, TraceID: "t", Channel: "firefly", AccountID: "a", Action: ActionImage, Result: ResultSuccess},
	}
	got := Cap(items, 2)
	ids := traces(got)
	if len(got) != 2 {
		t.Fatalf("capped = %#v", ids)
	}
	sawAgg := false
	sawNewest := false
	for _, item := range got {
		if item.IsAggregate() {
			sawAgg = true
		}
		if item.ID == "newest" {
			sawNewest = true
		}
		if item.ID == "old" {
			t.Fatalf("old detail survived unordered cap: %#v", ids)
		}
	}
	if !sawAgg || !sawNewest {
		t.Fatalf("cap must keep aggregate + newest, got %#v", ids)
	}
}

func traces(items []Entry) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.TraceID)
	}
	return out
}

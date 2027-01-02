package usage

import (
	"context"
	"fmt"
	"testing"

	"github.com/jiujiu532/jovemage/internal/storage"
)

func TestSQLUsageQueryPageExactTotalAndStableOrdering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	domain, store, _ := newTestSQLUsageDomain(t)

	// 为目标账号写入 250 条用量记录（超过默认 200 上限），另写入 15 条其他账号/渠道干扰记录。
	rows := make([]storage.ChannelUsageRow, 0, 265)
	for i := 1; i <= 250; i++ {
		id := fmt.Sprintf("u-target-%03d", i)
		action := ActionImage
		if i%5 == 0 {
			action = ActionEdit
		}
		ts := float64(1700000000 + i)
		rows = append(rows, storage.ChannelUsageRow{
			EntryID:     id,
			EntryIDHash: storage.HashKeySHA256(id),
			TS:          ts,
			DayKey:      "2023-11-14",
			Channel:     "chatgpt",
			AccountID:   "acc-page-target",
			Action:      action,
			Result:      ResultSuccess,
			TraceID:     fmt.Sprintf("trace-%03d", i%10),
			QuotaCost:   1,
			PayloadJSON: storage.JSONText(fmt.Sprintf(`{"id":%q,"ts":%.0f,"channel":"chatgpt","account_id":"acc-page-target","action":%q,"result":"success","trace_id":%q}`, id, ts, action, fmt.Sprintf("trace-%03d", i%10))),
		})
	}
	for i := 1; i <= 15; i++ {
		id := fmt.Sprintf("u-other-%03d", i)
		ts := float64(1700005000 + i)
		rows = append(rows, storage.ChannelUsageRow{
			EntryID:     id,
			EntryIDHash: storage.HashKeySHA256(id),
			TS:          ts,
			DayKey:      "2023-11-14",
			Channel:     "vivify",
			AccountID:   "acc-other",
			Action:      ActionImage,
			Result:      ResultSuccess,
			TraceID:     "trace-other",
			CreditsCost: 2,
			PayloadJSON: storage.JSONText(fmt.Sprintf(`{"id":%q,"ts":%.0f,"channel":"vivify","account_id":"acc-other","action":"image","result":"success","trace_id":"trace-other"}`, id, ts)),
		})
	}
	if err := store.DB().WithContext(ctx).CreateInBatches(rows, 100).Error; err != nil {
		t.Fatalf("seed channel_usage failed: %v", err)
	}

	q := storage.UsageQuery{AccountID: "acc-page-target"}

	p1, total1, err := domain.QueryPage(ctx, q, 100, 0)
	if err != nil {
		t.Fatalf("page 1 failed: %v", err)
	}
	if total1 != 250 || len(p1) != 100 {
		t.Fatalf("page 1: len=%d total=%d, want len=100 total=250", len(p1), total1)
	}

	p2, total2, err := domain.QueryPage(ctx, q, 100, 100)
	if err != nil {
		t.Fatalf("page 2 failed: %v", err)
	}
	if total2 != 250 || len(p2) != 100 {
		t.Fatalf("page 2: len=%d total=%d, want len=100 total=250", len(p2), total2)
	}

	p3, total3, err := domain.QueryPage(ctx, q, 100, 200)
	if err != nil {
		t.Fatalf("page 3 failed: %v", err)
	}
	if total3 != 250 || len(p3) != 50 {
		t.Fatalf("page 3: len=%d total=%d, want len=50 total=250", len(p3), total3)
	}

	p4, total4, err := domain.QueryPage(ctx, q, 100, 300)
	if err != nil {
		t.Fatalf("page 4 failed: %v", err)
	}
	if total4 != 250 || len(p4) != 0 {
		t.Fatalf("page 4: len=%d total=%d, want len=0 total=250", len(p4), total4)
	}

	// 验证三页拼接正好覆盖全部 250 条记录，严格按 ts DESC 排序且无重叠/漏条。
	combined := make([]map[string]any, 0, 250)
	combined = append(combined, p1...)
	combined = append(combined, p2...)
	combined = append(combined, p3...)
	seen := make(map[string]bool, 250)
	for idx, item := range combined {
		wantID := fmt.Sprintf("u-target-%03d", 250-idx)
		gotID, _ := item["id"].(string)
		if gotID != wantID {
			t.Fatalf("item[%d] id=%q, want %q", idx, gotID, wantID)
		}
		if seen[gotID] {
			t.Fatalf("duplicate id %q across pages", gotID)
		}
		seen[gotID] = true
	}

	// 验证复合筛选条件（action + 时间窗口）返回精确筛选后 total。
	from := float64(1700000051)
	to := float64(1700000150)
	filtered, filteredTotal, err := domain.QueryPage(ctx, storage.UsageQuery{
		AccountID: "acc-page-target",
		Channel:   "chatgpt",
		Operation: ActionEdit,
		From:      &from,
		To:        &to,
	}, 10, 0)
	if err != nil {
		t.Fatalf("filtered QueryPage failed: %v", err)
	}
	// 51..150 中 5 的倍数共 20 条（55,60,...,150）。
	if filteredTotal != 20 || len(filtered) != 10 {
		t.Fatalf("filtered: len=%d total=%d, want len=10 total=20", len(filtered), filteredTotal)
	}

	// 验证负数 offset 与越界 limit 钳制。
	clamped, clampedTotal, err := domain.QueryPage(ctx, q, storage.MaxUsageLimit+500, -10)
	if err != nil {
		t.Fatalf("clamped QueryPage failed: %v", err)
	}
	if clampedTotal != 250 || len(clamped) != 250 {
		t.Fatalf("clamped: len=%d total=%d, want 250/250", len(clamped), clampedTotal)
	}

	defaulted, defaultTotal, err := domain.QueryPage(ctx, q, 0, 0)
	if err != nil {
		t.Fatalf("defaulted QueryPage failed: %v", err)
	}
	if defaultTotal != 250 || len(defaulted) != storage.DefaultUsageLimit {
		t.Fatalf("defaulted: len=%d total=%d, want %d/250", len(defaulted), defaultTotal, storage.DefaultUsageLimit)
	}
}

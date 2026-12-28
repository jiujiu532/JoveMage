package logs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/storage"
)

// TestP5ChannelFilterSQLLogsQueryAndExplainPlan 验证 SQL 调用日志按 channel_id 先过滤再聚合分页：
//   - 45 条 chatgpt + 45 条其他渠道（vivify/igly）交替混排 + 4 条无归属记录（含 gpt-image-2.6 模型）；
//   - 20 条/页 -> 第 1 页 20 条、第 2 页第 21-40 条、末页第 3 页 5 条且 has_more=false；
//   - total/facets/stats 仅统计匹配渠道集合；无归属记录仅出现在全部/all 中；
//   - 叠加日期与状态（failed/limited）筛选；
//   - 输出 SQLite EXPLAIN QUERY PLAN 核验跨库参数化查询语法与执行计划观察（不改动表结构或索引）。
func TestP5ChannelFilterSQLLogsQueryAndExplainPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	domain, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		QueueCapacity: 256,
		BatchSize:     32,
		FlushInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewSQLLogsDomain failed: %v", err)
	}
	defer func() { _ = domain.Close(context.Background()) }()

	baseTime := time.Date(2026, 12, 26, 9, 0, 0, 0, callLogZone)
	var expectedChatGPT []string
	var expectedChatGPTFailed27 []string
	var expectedChatGPTLimited []string

	seq := 0
	appendSeed := func(channel string, idx int) {
		seq++
		dayOffset := 0
		if seq > 32 && seq <= 64 {
			dayOffset = 1
		} else if seq > 64 {
			dayOffset = 2
		}
		ts := baseTime.AddDate(0, 0, dayOffset).Add(time.Duration(seq) * time.Second)
		dateStr := ts.Format("2006-01-02")

		status := "success"
		httpStatus := 200
		switch idx % 5 {
		case 1:
			status = "failed"
			httpStatus = 502
		case 2:
			status = "limited"
			httpStatus = 429
		}

		model := "gpt-image-2.6"
		switch channel {
		case "vivify":
			model = "vivify-flux"
		case "igly":
			model = "igly-sdxl"
		}

		id := fmt.Sprintf("sql-log-%03d-%s", seq, firstNonEmptyString(channel, "none"))
		detail := map[string]any{
			"endpoint":    "/v1/images/generations",
			"model":       model,
			"status":      status,
			"http_status": httpStatus,
			"account_id":  fmt.Sprintf("token:%010d", idx%3+1),
		}
		if channel != "" {
			detail["channel"] = channel
		}
		if err := domain.AppendCall(ctx, map[string]any{
			"id":      id,
			"time":    ts.Format("2006-01-02 15:04:05"),
			"type":    "call",
			"summary": fmt.Sprintf("POST /v1/images/generations [%s] %s", model, status),
			"detail":  detail,
		}); err != nil {
			t.Fatalf("AppendCall(%s) failed: %v", id, err)
		}

		if channel == "chatgpt" {
			expectedChatGPT = append(expectedChatGPT, id)
			if status == "failed" && dateStr == "2026-12-27" {
				expectedChatGPTFailed27 = append(expectedChatGPTFailed27, id)
			}
			if status == "limited" {
				expectedChatGPTLimited = append(expectedChatGPTLimited, id)
			}
		}
	}

	for i := 0; i < 45; i++ {
		appendSeed("chatgpt", i)
		if i%2 == 0 {
			appendSeed("vivify", i)
		} else {
			appendSeed("igly", i)
		}
		if i == 5 || i == 15 || i == 25 || i == 35 {
			appendSeed("", i)
		}
	}
	if err := domain.Flush(ctx); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}

	// 反转为 newest-first
	reverseStrings := func(in []string) []string {
		out := make([]string, len(in))
		for i := range in {
			out[i] = in[len(in)-1-i]
		}
		return out
	}
	expectedChatGPT = reverseStrings(expectedChatGPT)
	expectedChatGPTFailed27 = reverseStrings(expectedChatGPTFailed27)
	expectedChatGPTLimited = reverseStrings(expectedChatGPTLimited)

	// 第 1 页（1-20）、第 2 页（21-40）、末页第 3 页（41-45）
	for _, tc := range []struct {
		name        string
		offset      int
		wantLen     int
		wantHasMore bool
		wantIDs     []string
	}{
		{"page1", 0, 20, true, expectedChatGPT[0:20]},
		{"page2", 20, 20, true, expectedChatGPT[20:40]},
		{"page3", 40, 5, false, expectedChatGPT[40:45]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := domain.QueryLogs(ctx, LogQuery{
				Channel: "chatgpt",
				Limit:   20,
				Offset:  tc.offset,
			})
			if err != nil {
				t.Fatalf("QueryLogs failed: %v", err)
			}
			if res.Total != 45 || res.HasMore != tc.wantHasMore || len(res.Items) != tc.wantLen {
				t.Fatalf("meta = total:%d hasMore:%v len:%d, want total:45 hasMore:%v len:%d",
					res.Total, res.HasMore, len(res.Items), tc.wantHasMore, tc.wantLen)
			}
			for i, wantID := range tc.wantIDs {
				if res.Items[i]["id"] != wantID {
					t.Fatalf("item[%d].id = %v, want %s", i, res.Items[i]["id"], wantID)
				}
			}
			// 聚合口径：facets 与 stats 均只覆盖 45 条 chatgpt 记录（不含 vivify/igly 或无归属记录）
			if res.Stats["total"] != 45 || res.Stats["image"] != 45 {
				t.Fatalf("unexpected stats: %+v", res.Stats)
			}
			if len(res.Facets["models"]) != 1 || res.Facets["models"]["gpt-image-2.6"] != 45 {
				t.Fatalf("unexpected model facets (must exclude vivify/igly/unattributed): %+v", res.Facets["models"])
			}
		})
	}

	// 叠加日期 + failed 状态
	failed27, err := domain.QueryLogs(ctx, LogQuery{
		Channel:   "ChatGPT",
		Status:    "failed",
		StartDate: "2026-12-27",
		EndDate:   "2026-12-27",
		Limit:     20,
	})
	if err != nil {
		t.Fatalf("failed27 query failed: %v", err)
	}
	if failed27.Total != len(expectedChatGPTFailed27) || len(failed27.Items) != len(expectedChatGPTFailed27) {
		t.Fatalf("failed27 total=%d want=%d", failed27.Total, len(expectedChatGPTFailed27))
	}
	for i, wantID := range expectedChatGPTFailed27 {
		if failed27.Items[i]["id"] != wantID {
			t.Fatalf("failed27[%d] = %v want %s", i, failed27.Items[i]["id"], wantID)
		}
	}

	// 叠加 limited 状态
	limitedRes, err := domain.QueryLogs(ctx, LogQuery{
		Channel: "chatgpt",
		Status:  "limited",
		Limit:   20,
	})
	if err != nil {
		t.Fatalf("limited query failed: %v", err)
	}
	if limitedRes.Total != len(expectedChatGPTLimited) || limitedRes.Stats["limited"] != len(expectedChatGPTLimited) {
		t.Fatalf("limited total=%d stats=%+v want=%d", limitedRes.Total, limitedRes.Stats, len(expectedChatGPTLimited))
	}

	// 空值与 "all" 返回全部 94 条（包含 4 条未归属记录）
	for _, ch := range []string{"", "all", " ALL "} {
		allRes, err := domain.QueryLogs(ctx, LogQuery{Channel: ch, Limit: 20})
		if err != nil {
			t.Fatalf("QueryLogs(channel=%q) failed: %v", ch, err)
		}
		if allRes.Total != 94 {
			t.Fatalf("QueryLogs(channel=%q) total=%d want=94", ch, allRes.Total)
		}
	}

	// 记录 SQLite EXPLAIN QUERY PLAN（验证跨库参数化条件可执行且不改 schema/索引）
	type explainRow struct {
		ID     int    `gorm:"column:id"`
		Parent int    `gorm:"column:parent"`
		NotUsed int   `gorm:"column:notused"`
		Detail string `gorm:"column:detail"`
	}
	var plan []explainRow
	rawSQL := "EXPLAIN QUERY PLAN SELECT * FROM " + storage.TableCallLogs +
		" WHERE LOWER(channel_id) = ? ORDER BY created_at_ms DESC, seq_id DESC LIMIT 20 OFFSET 20"
	if err := store.DB().Raw(rawSQL, "chatgpt").Scan(&plan).Error; err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN failed: %v", err)
	}
	if len(plan) == 0 {
		t.Fatal("expected non-empty EXPLAIN QUERY PLAN rows")
	}
	var lines []string
	for _, row := range plan {
		lines = append(lines, row.Detail)
	}
	t.Logf("SQLite EXPLAIN QUERY PLAN (jm_call_logs LOWER(channel_id)): %s", strings.Join(lines, " | "))
}

// TestP5ChannelFilterSQLLogsMixedCaseAndTopLevelChannel 回归验证：
//   - buildCallLogRow 按 detail.channel -> detail.channel_id -> 顶层 channel -> 顶层 channel_id 顺序提取并小写规范化，与 JSONL 路径完全对齐；
//   - 存量/恢复写入的混合大小写行（如 "ChatGPT"、"ViViFy"）通过 LOWER(channel_id) = ? 在三库上保持一致命中。
func TestP5ChannelFilterSQLLogsMixedCaseAndTopLevelChannel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	domain, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		QueueCapacity: 64,
		BatchSize:     16,
		FlushInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewSQLLogsDomain failed: %v", err)
	}
	defer func() { _ = domain.Close(context.Background()) }()

	records := []map[string]any{
		{
			"id":      "mix-detail-channel",
			"time":    "2026-12-27 10:00:01",
			"type":    "call",
			"summary": "detail mixed case",
			"detail": map[string]any{
				"endpoint": "/v1/images/generations",
				"model":    "gpt-image-2.6",
				"status":   "success",
				"channel":  "  ChatGPT  ",
			},
		},
		{
			"id":      "mix-detail-channel-id",
			"time":    "2026-12-27 10:00:02",
			"type":    "call",
			"summary": "detail channel_id mixed case",
			"detail": map[string]any{
				"endpoint":   "/v1/images/generations",
				"model":      "vivify-flux",
				"status":     "success",
				"channel_id": "ViViFy",
			},
		},
		{
			"id":      "mix-top-channel",
			"time":    "2026-12-27 10:00:03",
			"type":    "call",
			"summary": "top-level channel",
			"channel": "  ChatGPT  ",
			"detail": map[string]any{
				"endpoint": "/v1/images/generations",
				"model":    "gpt-image-2.6",
				"status":   "success",
			},
		},
		{
			"id":         "mix-top-channel-id",
			"time":       "2026-12-27 10:00:04",
			"type":       "call",
			"summary":    "top-level channel_id",
			"channel_id": "IgLy",
			"detail": map[string]any{
				"endpoint": "/v1/images/generations",
				"model":    "igly-sdxl",
				"status":   "success",
			},
		},
		{
			"id":      "mix-detail-precedence",
			"time":    "2026-12-27 10:00:05",
			"type":    "call",
			"summary": "detail takes precedence over top-level",
			"channel": "igly",
			"detail": map[string]any{
				"endpoint": "/v1/images/generations",
				"model":    "vivify-flux",
				"status":   "success",
				"channel":  "Vivify",
			},
		},
		{
			"id":      "mix-unattributed",
			"time":    "2026-12-27 10:00:06",
			"type":    "call",
			"summary": "no channel field",
			"detail": map[string]any{
				"endpoint": "/v1/images/generations",
				"model":    "gpt-image-2.6",
				"status":   "success",
			},
		},
	}

	for _, rec := range records {
		if err := domain.AppendCall(ctx, rec); err != nil {
			t.Fatalf("AppendCall(%v) failed: %v", rec["id"], err)
		}
	}
	if err := domain.Flush(ctx); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}

	// 验证入库落盘字段已统一小写规范化且保留正确优先级
	wantStored := map[string]string{
		"mix-detail-channel":    "chatgpt",
		"mix-detail-channel-id": "vivify",
		"mix-top-channel":       "chatgpt",
		"mix-top-channel-id":    "igly",
		"mix-detail-precedence": "vivify",
		"mix-unattributed":      "",
	}
	for id, wantCh := range wantStored {
		var row storage.CallLogRow
		if err := store.DB().Where("log_id_hash = ?", storage.HashKeySHA256(id)).First(&row).Error; err != nil {
			t.Fatalf("load row %s failed: %v", id, err)
		}
		if row.ChannelID != wantCh {
			t.Fatalf("stored row %s channel_id = %q, want %q", id, row.ChannelID, wantCh)
		}
	}

	// 直接写入存量/恢复混合大小写行，绕过 buildCallLogRow 规范化，确保 LOWER(channel_id) = ? 真正受测。
	legacyRows := []storage.CallLogRow{
		{
			LogID:        "legacy-mixed-chatgpt",
			LogIDHash:    storage.HashKeySHA256("legacy-mixed-chatgpt"),
			LogType:      "call",
			TimeStr:      "2026-12-27 10:00:07",
			DateStr:      "2026-12-27",
			CreatedAtMs:  time.Date(2026, 12, 27, 10, 0, 7, 0, callLogZone).UTC().UnixMilli(),
			StatusCode:   200,
			StatusBucket: "success",
			Endpoint:     "/v1/images/generations",
			Model:        "gpt-image-2.6",
			ChannelID:    "ChatGPT",
			Summary:      "legacy mixed case row",
			DetailJSON:   storage.JSONText(`{"endpoint":"/v1/images/generations","model":"gpt-image-2.6","status":"success","channel":"ChatGPT"}`),
		},
		{
			LogID:        "legacy-mixed-vivify",
			LogIDHash:    storage.HashKeySHA256("legacy-mixed-vivify"),
			LogType:      "call",
			TimeStr:      "2026-12-27 10:00:08",
			DateStr:      "2026-12-27",
			CreatedAtMs:  time.Date(2026, 12, 27, 10, 0, 8, 0, callLogZone).UTC().UnixMilli(),
			StatusCode:   200,
			StatusBucket: "success",
			Endpoint:     "/v1/images/generations",
			Model:        "vivify-flux",
			ChannelID:    "ViViFy",
			Summary:      "legacy mixed case vivify",
			DetailJSON:   storage.JSONText(`{"endpoint":"/v1/images/generations","model":"vivify-flux","status":"success","channel":"ViViFy"}`),
		},
	}
	if err := store.DB().Create(&legacyRows).Error; err != nil {
		t.Fatalf("insert legacy mixed-case rows failed: %v", err)
	}
	var checkLegacy storage.CallLogRow
	if err := store.DB().Where("log_id_hash = ?", storage.HashKeySHA256("legacy-mixed-chatgpt")).First(&checkLegacy).Error; err != nil {
		t.Fatal(err)
	}
	if checkLegacy.ChannelID != "ChatGPT" {
		t.Fatalf("expected raw legacy channel_id 'ChatGPT', got %q", checkLegacy.ChannelID)
	}

	// 按规范小写渠道查询：必须同时命中混合大小写写入、顶层 channel 与存量混合大小写行
	gotChatGPT, err := domain.QueryLogs(ctx, LogQuery{Channel: "chatgpt", Limit: 20})
	if err != nil {
		t.Fatalf("QueryLogs(chatgpt) failed: %v", err)
	}
	if gotChatGPT.Total != 3 || len(gotChatGPT.Items) != 3 {
		t.Fatalf("chatgpt total=%d len=%d, want 3 (items=%+v)", gotChatGPT.Total, len(gotChatGPT.Items), gotChatGPT.Items)
	}
	wantChatGPTIDs := []string{"legacy-mixed-chatgpt", "mix-top-channel", "mix-detail-channel"}
	for i, wantID := range wantChatGPTIDs {
		if gotChatGPT.Items[i]["id"] != wantID {
			t.Fatalf("chatgpt item[%d].id = %v, want %s", i, gotChatGPT.Items[i]["id"], wantID)
		}
	}
	// 顶层 channel 记录读回时 detail.channel 应补齐为规范值 chatgpt
	topDetail, _ := gotChatGPT.Items[1]["detail"].(map[string]any)
	if topDetail["channel"] != "chatgpt" {
		t.Fatalf("top-level channel readback detail.channel = %v, want chatgpt", topDetail["channel"])
	}

	gotVivify, err := domain.QueryLogs(ctx, LogQuery{Channel: "vivify", Limit: 20})
	if err != nil {
		t.Fatalf("QueryLogs(vivify) failed: %v", err)
	}
	if gotVivify.Total != 3 {
		t.Fatalf("vivify total=%d, want 3", gotVivify.Total)
	}

	gotIgly, err := domain.QueryLogs(ctx, LogQuery{Channel: "igly", Limit: 20})
	if err != nil {
		t.Fatalf("QueryLogs(igly) failed: %v", err)
	}
	if gotIgly.Total != 1 || gotIgly.Items[0]["id"] != "mix-top-channel-id" {
		t.Fatalf("igly result = total:%d items:%+v, want 1 (mix-top-channel-id)", gotIgly.Total, gotIgly.Items)
	}

	gotAll, err := domain.QueryLogs(ctx, LogQuery{Channel: "", Limit: 20})
	if err != nil {
		t.Fatalf("QueryLogs(all) failed: %v", err)
	}
	if gotAll.Total != 8 {
		t.Fatalf("all total=%d, want 8", gotAll.Total)
	}
}

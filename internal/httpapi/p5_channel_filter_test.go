package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func openP5TestSQLStore(t *testing.T) *storage.SQLStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), storage.DefaultSQLiteFileName)
	store, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: "jm_p5_channel_filter_test_0001",
		AppVersion: "1.0.0-test",
	})
	if err != nil {
		t.Fatalf("OpenSQL failed: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

type p5SeedLog struct {
	ID         string
	Time       string
	Date       string
	Type       string
	Channel    string
	Status     string // success | failed | limited
	HTTPStatus int
	Endpoint   string
	Model      string
	Account    string
	TraceID    string
	ErrMsg     string
}

func buildP5InterleavedLogFixtures() []p5SeedLog {
	// 固定时间递增序列（oldest -> newest），最终列表为 newest-first：
	// - 45 条目标渠道 chatgpt（与 45 条其他渠道 vivify/igly 交替混排）
	// - 4 条缺失渠道归属记录（channel == ""，刻意携带 gpt-image-2.6 验证不按模型猜测渠道）
	baseTime := time.Date(2026, 12, 26, 8, 0, 0, 0, time.FixedZone("CST", 8*3600))
	fixtures := make([]p5SeedLog, 0, 94)

	seq := 0
	appendItem := func(channel string, idxInGroup int, modelOverride string) {
		seq++
		// 跨 3 天分布：2026-12-26 / 2026-12-27 / 2026-12-28
		dayOffset := 0
		if seq > 32 && seq <= 64 {
			dayOffset = 1
		} else if seq > 64 {
			dayOffset = 2
		}
		ts := baseTime.AddDate(0, 0, dayOffset).Add(time.Duration(seq) * time.Second)

		status := "success"
		httpStatus := http.StatusOK
		errMsg := ""
		switch idxInGroup % 5 {
		case 1:
			status = "failed"
			httpStatus = http.StatusBadGateway
			errMsg = "upstream gateway error"
		case 2:
			status = "limited"
			httpStatus = http.StatusTooManyRequests
			errMsg = "rate_limit_exceeded"
		}

		endpoint := "/v1/images/generations"
		if idxInGroup%4 == 3 {
			endpoint = "/api/diagnostics/images"
		} else if idxInGroup%6 == 5 {
			endpoint = "/v1/images/edits"
		}

		model := modelOverride
		if model == "" {
			switch channel {
			case "chatgpt":
				model = "gpt-image-2.6"
			case "vivify":
				model = "vivify-flux"
			case "igly":
				model = "igly-sdxl"
			default:
				model = "gpt-image-2.6"
			}
		}

		acc := fmt.Sprintf("acc-%s-%d", channel, idxInGroup%3)
		if channel == "" {
			acc = "acc-legacy"
		}

		fixtures = append(fixtures, p5SeedLog{
			ID:         fmt.Sprintf("log-%03d-%s", seq, firstNonEmptyP5(channel, "unattributed")),
			Time:       ts.Format("2006-01-02 15:04:05"),
			Date:       ts.Format("2006-01-02"),
			Type:       "call",
			Channel:    channel,
			Status:     status,
			HTTPStatus: httpStatus,
			Endpoint:   endpoint,
			Model:      model,
			Account:    acc,
			TraceID:    fmt.Sprintf("trace-%03d", seq),
			ErrMsg:     errMsg,
		})
	}

	// 45 组交替混排：chatgpt 与 vivify/igly 交替插入，并在中间穿插 4 条无归属记录。
	for i := 0; i < 45; i++ {
		appendItem("chatgpt", i, "")
		other := "vivify"
		if i%2 == 1 {
			other = "igly"
		}
		appendItem(other, i, "")
		if i == 5 || i == 15 || i == 25 || i == 35 {
			// 刻意使用 gpt-image-2.6，但 channel 为空，用于验证绝不按模型猜测渠道。
			appendItem("", i, "gpt-image-2.6")
		}
	}
	return fixtures
}

func firstNonEmptyP5(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func expectedLogMatches(fixtures []p5SeedLog, channel, status, startDate, endDate string) []p5SeedLog {
	// 与服务端保持一致的 newest-first 顺序。
	out := make([]p5SeedLog, 0, len(fixtures))
	for i := len(fixtures) - 1; i >= 0; i-- {
		f := fixtures[i]
		if channel != "" && channel != "all" && f.Channel != channel {
			continue
		}
		if status != "" && f.Status != status {
			continue
		}
		if startDate != "" && f.Date < startDate {
			continue
		}
		if endDate != "" && f.Date > endDate {
			continue
		}
		out = append(out, f)
	}
	return out
}

func expectedLogStatsAndFacets(matched []p5SeedLog) (map[string]int, map[string]map[string]int) {
	stats := map[string]int{
		"total":   len(matched),
		"success": 0,
		"failed":  0,
		"limited": 0,
		"image":   0,
	}
	facets := map[string]map[string]int{
		"statuses":  {},
		"endpoints": {},
		"models":    {},
		"accounts":  {},
	}
	for _, m := range matched {
		facets["statuses"][m.Status]++
		facets["endpoints"][m.Endpoint]++
		facets["models"][m.Model]++
		facets["accounts"][m.Account]++
		switch m.Status {
		case "success":
			stats["success"]++
		case "failed":
			stats["failed"]++
		case "limited":
			stats["limited"]++
		}
		if strings.Contains(strings.ToLower(m.Endpoint), "/images/") {
			stats["image"]++
		}
	}
	return stats, facets
}

func TestP5ChannelFilterLogsInterleavedPaginationAndParity(t *testing.T) {
	fixtures := buildP5InterleavedLogFixtures()
	if len(fixtures) != 94 {
		t.Fatalf("fixture len = %d, want 94", len(fixtures))
	}

	// 1. SQL 读路径
	sqlStore := openP5TestSQLStore(t)
	sqlDomain, err := logs.NewSQLLogsDomain(context.Background(), sqlStore, logs.SQLLogsConfig{
		QueueCapacity: 256,
		BatchSize:     32,
		FlushInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewSQLLogsDomain failed: %v", err)
	}
	t.Cleanup(func() { _ = sqlDomain.Close(context.Background()) })

	// 2. JSONL 文件读路径
	jsonlPath := filepath.Join(t.TempDir(), "logs.jsonl")
	var jsonlLines []string

	// 3. 内存 CallRecorder 读路径
	calls := observability.NewCallRecorder()

	for _, f := range fixtures {
		detail := map[string]any{
			"endpoint":        f.Endpoint,
			"model":           f.Model,
			"status":          f.Status,
			"http_status":     f.HTTPStatus,
			"account_email":   f.Account,
			"conversation_id": f.TraceID,
			"trace_id":        f.TraceID,
		}
		if f.Channel != "" {
			detail["channel"] = f.Channel
		}
		if f.ErrMsg != "" {
			detail["error"] = f.ErrMsg
		}
		rawRec := map[string]any{
			"id":      f.ID,
			"time":    f.Time,
			"type":    f.Type,
			"summary": fmt.Sprintf("POST %s [%s] %s", f.Endpoint, f.Model, f.Status),
			"detail":  detail,
		}
		if err := sqlDomain.AppendCall(context.Background(), rawRec); err != nil {
			t.Fatalf("SQL AppendCall(%s): %v", f.ID, err)
		}
		line, err := json.Marshal(rawRec)
		if err != nil {
			t.Fatal(err)
		}
		jsonlLines = append(jsonlLines, string(line))

		started, _ := calls.Start(context.Background(), observability.CallInfo{
			CallID:     f.ID,
			TraceID:    f.TraceID,
			Time:       f.Time,
			Endpoint:   f.Endpoint,
			Model:      f.Model,
			ChannelID:  f.Channel,
			Operation:  "image",
			IdentityID: f.Account,
		})
		var callErr error
		if f.ErrMsg != "" {
			callErr = errors.New(f.ErrMsg)
		}
		started.Complete(f.HTTPStatus, callErr)
	}
	if err := sqlDomain.Flush(context.Background()); err != nil {
		t.Fatalf("SQL Flush failed: %v", err)
	}
	if err := os.WriteFile(jsonlPath, []byte(strings.Join(jsonlLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfgStore, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	backends := []struct {
		name      string
		wantScope string
		handler   http.Handler
	}{
		{
			name:      "sql",
			wantScope: "sql",
			handler: NewWithOptions(Options{
				Config:   cfgStore,
				LogsRepo: sqlDomain,
			}),
		},
		{
			name:      "jsonl",
			wantScope: "window",
			handler: NewWithOptions(Options{
				Config:   cfgStore,
				LogsPath: jsonlPath,
			}),
		},
		{
			name:      "memory_calls",
			wantScope: "window",
			handler: NewWithOptions(Options{
				Config: cfgStore,
				Calls:  calls,
			}),
		},
	}

	wantChatGPT := expectedLogMatches(fixtures, "chatgpt", "", "", "")
	if len(wantChatGPT) != 45 {
		t.Fatalf("expected 45 chatgpt logs, got %d", len(wantChatGPT))
	}
	wantChatGPTStats, wantChatGPTFacets := expectedLogStatsAndFacets(wantChatGPT)

	for _, b := range backends {
		t.Run(b.name, func(t *testing.T) {
			assertPage := func(queryStr string, wantAll []p5SeedLog, offset, limit int) {
				t.Helper()
				rec, payload := opsGet(t, b.handler, "/api/logs?"+queryStr, "test-auth")
				if rec.Code != http.StatusOK {
					t.Fatalf("%s query=%s status=%d body=%s", b.name, queryStr, rec.Code, rec.Body.String())
				}
				if payload["facets_scope"] != b.wantScope || payload["stats_scope"] != b.wantScope || payload["total_scope"] != b.wantScope {
					t.Fatalf("%s scopes=%v/%v/%v want %s", b.name, payload["facets_scope"], payload["stats_scope"], payload["total_scope"], b.wantScope)
				}
				wantTotal := len(wantAll)
				if int(payload["total"].(float64)) != wantTotal {
					t.Fatalf("%s query=%s total=%v want=%d", b.name, queryStr, payload["total"], wantTotal)
				}
				start := offset
				if start > wantTotal {
					start = wantTotal
				}
				end := start + limit
				if end > wantTotal {
					end = wantTotal
				}
				wantHasMore := end < wantTotal
				if payload["has_more"] != wantHasMore {
					t.Fatalf("%s query=%s has_more=%v want=%v", b.name, queryStr, payload["has_more"], wantHasMore)
				}
				items, _ := payload["items"].([]any)
				if len(items) != end-start {
					t.Fatalf("%s query=%s len(items)=%d want=%d", b.name, queryStr, len(items), end-start)
				}
				for i, rawItem := range items {
					row := rawItem.(map[string]any)
					wantItem := wantAll[start+i]
					if row["id"] != wantItem.ID {
						t.Fatalf("%s query=%s item[%d].id=%v want=%s", b.name, queryStr, i, row["id"], wantItem.ID)
					}
					if wantItem.Channel != "" {
						detail, _ := row["detail"].(map[string]any)
						if detail["channel"] != wantItem.Channel {
							t.Fatalf("%s query=%s item[%d].detail.channel=%v want=%s", b.name, queryStr, i, detail["channel"], wantItem.Channel)
						}
					}
				}
				wantStats, wantFacets := expectedLogStatsAndFacets(wantAll)
				gotStats, _ := payload["stats"].(map[string]any)
				for k, wantV := range wantStats {
					if int(gotStats[k].(float64)) != wantV {
						t.Fatalf("%s query=%s stats[%s]=%v want=%d (full stats=%v)", b.name, queryStr, k, gotStats[k], wantV, gotStats)
					}
				}
				gotFacets, _ := payload["facets"].(map[string]any)
				for facetKey, wantMap := range wantFacets {
					gotSub, _ := gotFacets[facetKey].(map[string]any)
					if len(gotSub) != len(wantMap) {
						t.Fatalf("%s query=%s facets[%s]=%v want=%v", b.name, queryStr, facetKey, gotSub, wantMap)
					}
					for vk, vc := range wantMap {
						if int(gotSub[vk].(float64)) != vc {
							t.Fatalf("%s query=%s facets[%s][%s]=%v want=%d", b.name, queryStr, facetKey, vk, gotSub[vk], vc)
						}
					}
				}
			}

			// 核心反例：45 条 chatgpt 混排，20 条/页 -> 第 1 页 20 条、第 2 页第 21-40 条、末页第 3 页 5 条
			assertPage("channel=chatgpt&limit=20&offset=0", wantChatGPT, 0, 20)
			assertPage("channel=chatgpt&limit=20&offset=20", wantChatGPT, 20, 20)
			assertPage("channel=chatgpt&limit=20&offset=40", wantChatGPT, 40, 20)

			// 大小写与空白规范化等价
			assertPage("channel=%20ChatGPT%20&limit=20&offset=20", wantChatGPT, 20, 20)

			// 显式核对 stats/facets 与期望一致
			recP2, p2 := opsGet(t, b.handler, "/api/logs?channel=chatgpt&limit=20&offset=20", "test-auth")
			if recP2.Code != http.StatusOK {
				t.Fatalf("status=%d", recP2.Code)
			}
			if int(p2["stats"].(map[string]any)["total"].(float64)) != wantChatGPTStats["total"] {
				t.Fatalf("stats total mismatch: %v", p2["stats"])
			}
			if int(p2["facets"].(map[string]any)["models"].(map[string]any)["gpt-image-2.6"].(float64)) != wantChatGPTFacets["models"]["gpt-image-2.6"] {
				t.Fatalf("facets models mismatch: %v", p2["facets"])
			}

			// 叠加状态 failed / limited 与日期区间筛选
			wantFailed := expectedLogMatches(fixtures, "chatgpt", "failed", "2026-12-27", "2026-12-27")
			assertPage("channel=chatgpt&status=failed&start_date=2026-12-27&end_date=2026-12-27&limit=20&offset=0", wantFailed, 0, 20)

			wantLimited := expectedLogMatches(fixtures, "chatgpt", "limited", "", "")
			assertPage("channel=chatgpt&status=limited&limit=20&offset=0", wantLimited, 0, 20)

			// 其他渠道 vivify / igly
			wantVivify := expectedLogMatches(fixtures, "vivify", "", "", "")
			assertPage("channel=vivify&limit=20&offset=0", wantVivify, 0, 20)
			wantIgly := expectedLogMatches(fixtures, "igly", "", "", "")
			assertPage("channel=igly&limit=20&offset=0", wantIgly, 0, 20)

			// 省略 / 空值 / all 均返回全部 94 条（含 4 条未归属记录）
			wantAll := expectedLogMatches(fixtures, "", "", "", "")
			assertPage("limit=20&offset=0", wantAll, 0, 20)
			assertPage("channel=&limit=20&offset=0", wantAll, 0, 20)
			assertPage("channel=all&limit=20&offset=0", wantAll, 0, 20)
			assertPage("channel=ALL&limit=20&offset=0", wantAll, 0, 20)
		})
	}
}

type p5SeedMedia struct {
	Meta media.MediaMetadata
	Tags []string
}

func buildP5InterleavedGalleryFixtures() []p5SeedMedia {
	// 固定时间递增序列（oldest -> newest），共 102 条：
	// - 49 条 chatgpt（含图片与少量视频/音频用于校验 counts 与 total_size）
	// - 49 条其他渠道（vivify / igly 交替）
	// - 4 条未归属记录（ChannelID == ""，刻意带 chatgpt 文件名/标签/gpt-image-2.6 模型验证不猜测）
	baseTime := time.Date(2026, 12, 25, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	fixtures := make([]p5SeedMedia, 0, 102)
	seq := 0

	appendItem := func(channel string, idxInGroup int) {
		seq++
		dayOffset := 0
		if seq > 34 && seq <= 68 {
			dayOffset = 1
		} else if seq > 68 {
			dayOffset = 2
		}
		ts := baseTime.AddDate(0, 0, dayOffset).Add(time.Duration(seq) * time.Second)
		dateStr := ts.Format("2006-01-02")
		datePath := ts.Format("2006/01/02")

		mType := media.TypeImage
		ext := ".png"
		if channel == "chatgpt" && idxInGroup == 3 {
			mType = media.TypeVideo
			ext = ".mp4"
		} else if channel == "chatgpt" && idxInGroup == 7 {
			mType = media.TypeMusic
			ext = ".mp3"
		}

		prefix := firstNonEmptyP5(channel, "chatgpt_legacy")
		rel := fmt.Sprintf("%s/%03d_%s%s", datePath, seq, prefix, ext)
		model := "gpt-image-2.6"
		switch channel {
		case "vivify":
			model = "vivify-pro"
		case "igly":
			model = "igly-fast"
		}

		var itemTags []string
		if idxInGroup%3 == 0 {
			itemTags = append(itemTags, "featured")
		}
		if channel == "" {
			// 刻意挂上 chatgpt 标签与 gpt-image-2.6 模型，验证绝不按标签或模型推断归属。
			itemTags = append(itemTags, "chatgpt")
		}

		fixtures = append(fixtures, p5SeedMedia{
			Meta: media.MediaMetadata{
				Rel:       rel,
				Size:      int64(1000 + seq*10),
				CreatedAt: ts.Format("2006-01-02 15:04:05"),
				MTime:     ts.Unix(),
				Date:      dateStr,
				Type:      mType,
				Local:     true,
				ChannelID: channel,
				Model:     model,
				Operation: "generate",
				TaskID:    fmt.Sprintf("task-%03d", seq),
			},
			Tags: itemTags,
		})
	}

	for i := 0; i < 49; i++ {
		appendItem("chatgpt", i)
		other := "vivify"
		if i%2 == 1 {
			other = "igly"
		}
		appendItem(other, i)
		if i == 5 || i == 17 || i == 29 || i == 41 {
			appendItem("", i)
		}
	}
	return fixtures
}

func expectedGalleryMatches(fixtures []p5SeedMedia, channel, startDate, endDate, tag string, mediaType media.MediaType) ([]p5SeedMedia, media.Counts, int64) {
	base := make([]p5SeedMedia, 0, len(fixtures))
	for i := len(fixtures) - 1; i >= 0; i-- {
		f := fixtures[i]
		if channel != "" && channel != "all" && f.Meta.ChannelID != channel {
			continue
		}
		if startDate != "" && f.Meta.Date < startDate {
			continue
		}
		if endDate != "" && f.Meta.Date > endDate {
			continue
		}
		if tag != "" && tag != "all" {
			found := false
			for _, t := range f.Tags {
				if t == tag {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		base = append(base, f)
	}

	var counts media.Counts
	counts.All = len(base)
	for _, f := range base {
		switch f.Meta.Type {
		case media.TypeVideo:
			counts.Video++
		case media.TypeMusic:
			counts.Music++
		default:
			counts.Image++
		}
	}

	selected := base
	if mediaType != "" && mediaType != media.TypeAll {
		selected = make([]p5SeedMedia, 0, len(base))
		for _, f := range base {
			if f.Meta.Type == mediaType {
				selected = append(selected, f)
			}
		}
	}
	var totalSize int64
	for _, f := range selected {
		totalSize += f.Meta.Size
	}
	return selected, counts, totalSize
}

func TestP5ChannelFilterGalleryInterleavedPaginationAndStorageCount(t *testing.T) {
	fixtures := buildP5InterleavedGalleryFixtures()
	if len(fixtures) != 102 {
		t.Fatalf("gallery fixture len = %d, want 102", len(fixtures))
	}

	sqlStore := openP5TestSQLStore(t)
	sqlCat, err := media.NewSQLCatalog(sqlStore)
	if err != nil {
		t.Fatal(err)
	}
	sqlTags, err := media.NewSQLTagStore(sqlStore)
	if err != nil {
		t.Fatal(err)
	}

	memCat := media.NewMemoryCatalog()
	memTags := media.NewMemoryTagStore()

	for _, f := range fixtures {
		if err := sqlCat.Upsert(f.Meta); err != nil {
			t.Fatalf("SQLCatalog.Upsert(%s): %v", f.Meta.Rel, err)
		}
		if err := memCat.Upsert(f.Meta); err != nil {
			t.Fatalf("MemoryCatalog.Upsert(%s): %v", f.Meta.Rel, err)
		}
		if len(f.Tags) > 0 {
			if _, err := sqlTags.Set(f.Meta.Rel, f.Tags); err != nil {
				t.Fatal(err)
			}
			if _, err := memTags.Set(f.Meta.Rel, f.Tags); err != nil {
				t.Fatal(err)
			}
		}
	}

	sqlHandler := galleryTestHandler(t, nil, &media.Gallery{Catalog: sqlCat, Tags: sqlTags})
	memHandler := galleryTestHandler(t, nil, &media.Gallery{Catalog: memCat, Tags: memTags})

	doGallery := func(h http.Handler, queryStr string) media.GalleryResponse {
		t.Helper()
		path := "/api/images"
		if queryStr != "" {
			path += "?" + queryStr
		}
		req := newAdminAuthedRequest(t, h, "test-admin", http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		return decodeGalleryResponse(t, rec.Body.Bytes())
	}

	assertGalleryPage := func(queryStr, channel, startDate, endDate, tag string, mt media.MediaType, offset, limit int) {
		t.Helper()
		wantItems, wantCounts, wantSize := expectedGalleryMatches(fixtures, channel, startDate, endDate, tag, mt)
		gotSQL := doGallery(sqlHandler, queryStr)
		gotMem := doGallery(memHandler, queryStr)

		for _, pair := range []struct {
			name string
			got  media.GalleryResponse
		}{
			{"sql", gotSQL},
			{"memory", gotMem},
		} {
			got := pair.got
			if got.Total != len(wantItems) {
				t.Fatalf("%s query=%s total=%d want=%d", pair.name, queryStr, got.Total, len(wantItems))
			}
			if got.TotalSize != wantSize {
				t.Fatalf("%s query=%s total_size=%d want=%d", pair.name, queryStr, got.TotalSize, wantSize)
			}
			if got.Counts != wantCounts {
				t.Fatalf("%s query=%s counts=%+v want=%+v", pair.name, queryStr, got.Counts, wantCounts)
			}
			wantPageCount := 1
			if len(wantItems) > 0 && limit > 0 {
				wantPageCount = (len(wantItems) + limit - 1) / limit
			}
			wantPage := offset/limit + 1
			if got.Page != wantPage || got.PageCount != wantPageCount || got.HasMore != (wantPage < wantPageCount) {
				t.Fatalf("%s query=%s pagination page=%d/%d has_more=%v want=%d/%d has_more=%v",
					pair.name, queryStr, got.Page, got.PageCount, got.HasMore, wantPage, wantPageCount, wantPage < wantPageCount)
			}
			end := offset + limit
			if end > len(wantItems) {
				end = len(wantItems)
			}
			wantSlice := wantItems[offset:end]
			if len(got.Items) != len(wantSlice) {
				t.Fatalf("%s query=%s len(items)=%d want=%d", pair.name, queryStr, len(got.Items), len(wantSlice))
			}
			for i := range wantSlice {
				if got.Items[i].Rel != wantSlice[i].Meta.Rel || got.Items[i].ChannelID != wantSlice[i].Meta.ChannelID {
					t.Fatalf("%s query=%s item[%d] = (%s, %s) want (%s, %s)",
						pair.name, queryStr, i, got.Items[i].Rel, got.Items[i].ChannelID, wantSlice[i].Meta.Rel, wantSlice[i].Meta.ChannelID)
				}
				if !reflect.DeepEqual(got.Items[i].Tags, wantSlice[i].Tags) && !(len(got.Items[i].Tags) == 0 && len(wantSlice[i].Tags) == 0) {
					t.Fatalf("%s query=%s item[%d] tags=%v want=%v", pair.name, queryStr, i, got.Items[i].Tags, wantSlice[i].Tags)
				}
			}
		}

		// 验证 SQL 与 Memory 结果完全一致
		if gotSQL.Total != gotMem.Total || gotSQL.TotalSize != gotMem.TotalSize || gotSQL.Counts != gotMem.Counts ||
			gotSQL.Page != gotMem.Page || gotSQL.PageCount != gotMem.PageCount || gotSQL.HasMore != gotMem.HasMore {
			t.Fatalf("SQL vs Memory mismatch on %q:\nSQL=%+v\nMEM=%+v", queryStr, gotSQL, gotMem)
		}
	}

	// 核心反例：49 张 chatgpt 混排，24 张/页 -> 第 1 页 24 张、第 2 页第 25-48 张、末页第 3 页 1 张
	assertGalleryPage("channel=chatgpt&limit=24&offset=0", "chatgpt", "", "", "", media.TypeAll, 0, 24)
	assertGalleryPage("channel=chatgpt&limit=24&offset=24", "chatgpt", "", "", "", media.TypeAll, 24, 24)
	assertGalleryPage("channel=chatgpt&limit=24&offset=48", "chatgpt", "", "", "", media.TypeAll, 48, 24)
	assertGalleryPage("channel=%20ChatGPT%20&limit=24&offset=24", "chatgpt", "", "", "", media.TypeAll, 24, 24)

	// 叠加日期、标签与媒体类型筛选
	assertGalleryPage("channel=chatgpt&start_date=2026-12-26&end_date=2026-12-26&limit=24&offset=0", "chatgpt", "2026-12-26", "2026-12-26", "", media.TypeAll, 0, 24)
	assertGalleryPage("channel=chatgpt&tag=featured&limit=24&offset=0", "chatgpt", "", "", "featured", media.TypeAll, 0, 24)
	assertGalleryPage("channel=chatgpt&media_type=image&limit=24&offset=0", "chatgpt", "", "", "", media.TypeImage, 0, 24)

	// 其他渠道 vivify / igly
	assertGalleryPage("channel=vivify&limit=24&offset=0", "vivify", "", "", "", media.TypeAll, 0, 24)
	assertGalleryPage("channel=igly&limit=24&offset=0", "igly", "", "", "", media.TypeAll, 0, 24)

	// 省略 / 空值 / all 均返回全部 102 条（含 4 条未归属记录）
	assertGalleryPage("limit=24&offset=0", "", "", "", "", media.TypeAll, 0, 24)
	assertGalleryPage("channel=&limit=24&offset=0", "", "", "", "", media.TypeAll, 0, 24)
	assertGalleryPage("channel=all&limit=24&offset=0", "", "", "", "", media.TypeAll, 0, 24)
	assertGalleryPage("channel=ALL&limit=24&offset=0", "", "", "", "", media.TypeAll, 0, 24)

	// 验证 P4 /api/images/storage 的全局 catalog_count 不随列表筛选变化（恒为 102）
	storageReq := newAdminAuthedRequest(t, sqlHandler, "test-admin", http.MethodGet, "/api/images/storage", nil)
	storageRec := httptest.NewRecorder()
	sqlHandler.ServeHTTP(storageRec, storageReq)
	if storageRec.Code != http.StatusOK {
		t.Fatalf("/api/images/storage status=%d body=%s", storageRec.Code, storageRec.Body.String())
	}
	var storagePayload map[string]any
	if err := json.Unmarshal(storageRec.Body.Bytes(), &storagePayload); err != nil {
		t.Fatal(err)
	}
	if int(storagePayload["catalog_count"].(float64)) != 102 {
		t.Fatalf("catalog_count = %v, want 102 (must stay global)", storagePayload["catalog_count"])
	}
}

func TestP5ChannelFilterValidationAuthAndHeadContract(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	userKeys := []map[string]any{
		{"id": "user-1", "name": "Key1", "key_hash": auth.HashKey("sk-user-only"), "enabled": true, "allowed_channels": []any{"chatgpt"}},
	}
	memCat := media.NewMemoryCatalog()
	_ = memCat.Upsert(media.MediaMetadata{Rel: "2026/12/27/ok.png", Size: 12, CreatedAt: "2026-12-27 10:00:00", Date: "2026-12-27", ChannelID: "chatgpt"})
	calls := observability.NewCallRecorder()
	started, _ := calls.Start(context.Background(), observability.CallInfo{
		CallID: "c1", Time: "2026-12-27 10:00:00", Endpoint: "/v1/images/generations", Model: "gpt-image-2.6", ChannelID: "chatgpt",
	})
	started.Complete(http.StatusOK, nil)

	handler := NewWithOptions(Options{
		Config:  store,
		Calls:   calls,
		Storage: storage.Memory{AuthKeys: userKeys},
		Media:   &media.Gallery{Catalog: memCat, Tags: media.NewMemoryTagStore()},
	})

	endpoints := []string{"/api/logs", "/api/logs/", "/api/images", "/api/images/"}

	// 1. 先鉴权再校验参数：未登录或使用 API Key 访问非法 channel 必须返回 401，绝不泄露参数校验状态。
	for _, ep := range endpoints {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run("unauth_"+method+"_"+ep, func(t *testing.T) {
				req := httptest.NewRequest(method, ep+"?channel=firefly", nil)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("%s %s unauth status=%d body=%s", method, ep, rec.Code, rec.Body.String())
				}
				if method == http.MethodHead && rec.Body.Len() != 0 {
					t.Fatalf("HEAD %s must have empty body, got %q", ep, rec.Body.String())
				}
			})

			t.Run("apikey_"+method+"_"+ep, func(t *testing.T) {
				req := httptest.NewRequest(method, ep+"?channel=chatgpt&channel=vivify", nil)
				req.Header.Set("Authorization", "Bearer sk-user-only")
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("%s %s apikey status=%d body=%s", method, ep, rec.Code, rec.Body.String())
				}
				if method == http.MethodHead && rec.Body.Len() != 0 {
					t.Fatalf("HEAD %s must have empty body, got %q", ep, rec.Body.String())
				}
			})
		}
	}

	// 2. 非法值、已删除历史渠道、重复参数、畸形转义与含敏感输入值均返回脱敏 400（不回显原始输入）
	const secretProbe = "sk-secret-probe-do-not-echo-987654"
	invalidQueries := []string{
		"channel=unknown",
		"channel=firefly",
		"channel=gptimage2",
		"channel=elss",
		"channel=tokshub",
		"channel=chatgpt,vivify",
		"channel=chatgpt&channel=vivify",
		"channel=chatgpt&channel=chatgpt",
		"channel=chatgpt&channel=",
		"channel=chatgpt&channel",
		"channel=all&channel=all",
		"channel=%ZZ",
		"%63hannel=firefly",
		"channel=chatgpt%0a",
		"channel=chatgpt%09",
		"channel=chatgpt%7f",
		"channel=%C2%85",
		"channel=%C2%85chatgpt",
		"channel=%C2%A0",
		"channel=%E2%80%A8",
		"channel=%E3%80%80",
		"channel=%C4%B0gly",
		"channel=%FF",
		"channel=chatgpt;a=1",
		"channel=" + secretProbe,
	}

	for _, ep := range []string{"/api/logs", "/api/images"} {
		for _, q := range invalidQueries {
			t.Run("invalid_GET_"+ep+"_"+q, func(t *testing.T) {
				req := newAdminAuthedRequest(t, handler, "test-admin", http.MethodGet, ep+"?"+q, nil)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("GET %s?%s status=%d want=400 body=%s", ep, q, rec.Code, rec.Body.String())
				}
				body := rec.Body.String()
				if strings.Contains(body, secretProbe) || strings.Contains(body, "firefly") || strings.Contains(body, "unknown") {
					t.Fatalf("GET %s?%s error echoed raw user input: %s", ep, q, body)
				}
				var payload map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
					t.Fatalf("invalid json error body: %v (%s)", err, body)
				}
				detail, ok := payload["detail"].(map[string]any)
				if !ok || detail["code"] != "invalid_channel" || strings.TrimSpace(fmt.Sprint(detail["error"])) == "" {
					t.Fatalf("unexpected 400 envelope: %#v", payload)
				}
			})

			t.Run("invalid_HEAD_"+ep+"_"+q, func(t *testing.T) {
				req := newAdminAuthedRequest(t, handler, "test-admin", http.MethodHead, ep+"?"+q, nil)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("HEAD %s?%s status=%d want=400 body=%s", ep, q, rec.Code, rec.Body.String())
				}
				if rec.Body.Len() != 0 {
					t.Fatalf("HEAD %s?%s must have empty body, got %q", ep, q, rec.Body.String())
				}
				if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
					t.Fatalf("HEAD %s?%s content-type=%q", ep, q, rec.Header().Get("Content-Type"))
				}
			})
		}

		// 3. 合法 HEAD 请求返回 200 且无正文
		for _, validQ := range []string{"", "channel=all", "channel=chatgpt", "channel=vivify", "channel=igly"} {
			t.Run("valid_HEAD_"+ep+"_"+validQ, func(t *testing.T) {
				target := ep
				if validQ != "" {
					target += "?" + validQ
				}
				req := newAdminAuthedRequest(t, handler, "test-admin", http.MethodHead, target, nil)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("HEAD %s status=%d body=%s", target, rec.Code, rec.Body.String())
				}
				if rec.Body.Len() != 0 {
					t.Fatalf("HEAD %s must have empty body, got %q", target, rec.Body.String())
				}
				if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
					t.Fatalf("HEAD %s content-type=%q", target, rec.Header().Get("Content-Type"))
				}
			})
		}
	}
}

type p5UnreadyStorage struct {
	storage.Memory
}

func (p5UnreadyStorage) BusinessStorageReady() bool {
	return false
}

func (p5UnreadyStorage) UnreadyDomains() []string {
	return []string{storage.DomainLogs, storage.DomainGallery}
}

// TestP5ChannelFilterHTTPBoundaryCasesAndDomainNotReadyOrder 覆盖：
//   - 503 business_storage_not_ready 早于 400 invalid_channel；
//   - 边界合法查询参数：?channel（无等号）、?Channel=firefly（键大小写敏感忽略）、?&&、?channel=+chatgpt+。
func TestP5ChannelFilterHTTPBoundaryCasesAndDomainNotReadyOrder(t *testing.T) {
	cfgStore, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 业务域未就绪时，503 domainNotReady 必须早于 400 invalid_channel（GET/HEAD 均成立）
	unreadyHandler := NewWithOptions(Options{
		Config:  cfgStore,
		Storage: p5UnreadyStorage{},
	})
	for _, ep := range []string{"/api/logs", "/api/logs/", "/api/images", "/api/images/"} {
		for _, q := range []string{"channel=firefly", "channel=chatgpt&channel=vivify", "channel=%C2%85"} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				t.Run("unready_"+method+"_"+ep+"_"+q, func(t *testing.T) {
					req := newAdminAuthedRequest(t, unreadyHandler, "test-admin", method, ep+"?"+q, nil)
					rec := httptest.NewRecorder()
					unreadyHandler.ServeHTTP(rec, req)
					if rec.Code != http.StatusServiceUnavailable {
						t.Fatalf("%s %s?%s status=%d want=503 body=%s", method, ep, q, rec.Code, rec.Body.String())
					}
					if method == http.MethodHead {
						if rec.Body.Len() != 0 {
							t.Fatalf("HEAD %s?%s must have empty body, got %q", ep, q, rec.Body.String())
						}
						return
					}
					var payload map[string]any
					if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
						t.Fatalf("invalid json 503 body: %v (%s)", err, rec.Body.String())
					}
					detail, _ := payload["detail"].(map[string]any)
					if detail["code"] != "business_storage_not_ready" {
						t.Fatalf("%s %s?%s code=%v want=business_storage_not_ready (body=%s)", method, ep, q, detail["code"], rec.Body.String())
					}
				})
			}
		}
	}

	// 2. 边界合法查询：?channel、?Channel=firefly、?&&、?channel=+chatgpt+
	memCat := media.NewMemoryCatalog()
	_ = memCat.Upsert(media.MediaMetadata{Rel: "2026/12/27/chatgpt.png", Size: 100, CreatedAt: "2026-12-27 10:00:02", MTime: 1766800802, Date: "2026-12-27", Type: media.TypeImage, Local: true, ChannelID: "chatgpt"})
	_ = memCat.Upsert(media.MediaMetadata{Rel: "2026/12/27/vivify.png", Size: 200, CreatedAt: "2026-12-27 10:00:01", MTime: 1766800801, Date: "2026-12-27", Type: media.TypeImage, Local: true, ChannelID: "vivify"})

	calls := observability.NewCallRecorder()
	s1, _ := calls.Start(context.Background(), observability.CallInfo{
		CallID: "b-chatgpt", Time: "2026-12-27 10:00:02", Endpoint: "/v1/images/generations", Model: "gpt-image-2.6", ChannelID: "chatgpt",
	})
	s1.Complete(http.StatusOK, nil)
	s2, _ := calls.Start(context.Background(), observability.CallInfo{
		CallID: "b-vivify", Time: "2026-12-27 10:00:01", Endpoint: "/v1/images/generations", Model: "vivify-flux", ChannelID: "vivify",
	})
	s2.Complete(http.StatusOK, nil)

	handler := NewWithOptions(Options{
		Config: cfgStore,
		Calls:  calls,
		Media:  &media.Gallery{Catalog: memCat, Tags: media.NewMemoryTagStore()},
	})

	cases := []struct {
		name      string
		query     string
		wantTotal int
	}{
		{name: "bare_channel_no_equals", query: "channel", wantTotal: 2},
		{name: "capital_Channel_ignored", query: "Channel=firefly", wantTotal: 2},
		{name: "empty_ampersands", query: "&&", wantTotal: 2},
		{name: "plus_padded_chatgpt", query: "channel=+chatgpt+", wantTotal: 1},
	}

	for _, tc := range cases {
		t.Run("logs_"+tc.name, func(t *testing.T) {
			rec, payload := opsGet(t, handler, "/api/logs?"+tc.query, "test-admin")
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/logs?%s status=%d body=%s", tc.query, rec.Code, rec.Body.String())
			}
			if int(payload["total"].(float64)) != tc.wantTotal {
				t.Fatalf("GET /api/logs?%s total=%v want=%d", tc.query, payload["total"], tc.wantTotal)
			}
			headReq := newAdminAuthedRequest(t, handler, "test-admin", http.MethodHead, "/api/logs?"+tc.query, nil)
			headRec := httptest.NewRecorder()
			handler.ServeHTTP(headRec, headReq)
			if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
				t.Fatalf("HEAD /api/logs?%s status=%d body=%q", tc.query, headRec.Code, headRec.Body.String())
			}
		})

		t.Run("images_"+tc.name, func(t *testing.T) {
			req := newAdminAuthedRequest(t, handler, "test-admin", http.MethodGet, "/api/images?"+tc.query, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/images?%s status=%d body=%s", tc.query, rec.Code, rec.Body.String())
			}
			resp := decodeGalleryResponse(t, rec.Body.Bytes())
			if resp.Total != tc.wantTotal {
				t.Fatalf("GET /api/images?%s total=%d want=%d", tc.query, resp.Total, tc.wantTotal)
			}
			headReq := newAdminAuthedRequest(t, handler, "test-admin", http.MethodHead, "/api/images?"+tc.query, nil)
			headRec := httptest.NewRecorder()
			handler.ServeHTTP(headRec, headReq)
			if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
				t.Fatalf("HEAD /api/images?%s status=%d body=%q", tc.query, headRec.Code, headRec.Body.String())
			}
		})
	}
}

// TestP5ChannelFilterMixedCaseParityAndGalleryEmptyOutOfRangeHTTP 回归验证：
//   - SQL / JSONL / 内存日志与 SQL / 内存图库在混合大小写写入、存量混合大小写行（"ChatGPT"）、
//     日志顶层 channel 与图库 Extra["channel"] 路径上的全链路对齐；
//   - /api/images 空渠道结果集（total == 0）与非空越界 offset 在 SQL 与内存图库下分页完全对齐。
func TestP5ChannelFilterMixedCaseParityAndGalleryEmptyOutOfRangeHTTP(t *testing.T) {
	cfgStore, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// ---- Part A: /api/logs 三后端混合大小写 + 顶层 channel + 存量 "ChatGPT" 行对齐 ----
	sqlStore := openP5TestSQLStore(t)
	sqlLogs, err := logs.NewSQLLogsDomain(context.Background(), sqlStore, logs.SQLLogsConfig{
		QueueCapacity: 64,
		BatchSize:     16,
		FlushInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlLogs.Close(context.Background()) })

	if err := sqlLogs.AppendCall(context.Background(), map[string]any{
		"id": "h-mix-detail", "time": "2026-12-27 11:00:01", "type": "call", "summary": "detail",
		"detail": map[string]any{"endpoint": "/v1/images/generations", "model": "gpt-image-2.6", "status": "success", "channel": "  ChatGPT  "},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sqlLogs.AppendCall(context.Background(), map[string]any{
		"id": "h-mix-top", "time": "2026-12-27 11:00:02", "type": "call", "summary": "top",
		"channel": "ChatGPT",
		"detail":  map[string]any{"endpoint": "/v1/images/generations", "model": "gpt-image-2.6", "status": "success"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sqlLogs.AppendCall(context.Background(), map[string]any{
		"id": "h-mix-vivify", "time": "2026-12-27 11:00:03", "type": "call", "summary": "vivify",
		"detail": map[string]any{"endpoint": "/v1/images/generations", "model": "vivify-flux", "status": "success", "channel": "ViViFy"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sqlLogs.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	// 直接写入存量混合大小写行 "ChatGPT"，绕过入队规范化验证 LOWER(channel_id) = ?
	if err := sqlStore.DB().Create(&storage.CallLogRow{
		LogID:        "h-mix-legacy",
		LogIDHash:    storage.HashKeySHA256("h-mix-legacy"),
		LogType:      "call",
		TimeStr:      "2026-12-27 11:00:04",
		DateStr:      "2026-12-27",
		CreatedAtMs:  time.Date(2026, 12, 27, 11, 0, 4, 0, time.FixedZone("CST", 8*3600)).UTC().UnixMilli(),
		StatusCode:   200,
		StatusBucket: "success",
		Endpoint:     "/v1/images/generations",
		Model:        "gpt-image-2.6",
		ChannelID:    "ChatGPT",
		Summary:      "legacy",
		DetailJSON:   storage.JSONText(`{"endpoint":"/v1/images/generations","model":"gpt-image-2.6","status":"success","channel":"ChatGPT"}`),
	}).Error; err != nil {
		t.Fatal(err)
	}

	jsonlPath := filepath.Join(t.TempDir(), "mixed_logs.jsonl")
	jsonlRecords := []string{
		`{"id":"h-mix-detail","time":"2026-12-27 11:00:01","type":"call","summary":"detail","detail":{"endpoint":"/v1/images/generations","model":"gpt-image-2.6","status":"success","channel":"  ChatGPT  "}}`,
		`{"id":"h-mix-top","time":"2026-12-27 11:00:02","type":"call","summary":"top","channel":"ChatGPT","detail":{"endpoint":"/v1/images/generations","model":"gpt-image-2.6","status":"success"}}`,
		`{"id":"h-mix-vivify","time":"2026-12-27 11:00:03","type":"call","summary":"vivify","detail":{"endpoint":"/v1/images/generations","model":"vivify-flux","status":"success","channel":"ViViFy"}}`,
		`{"id":"h-mix-legacy","time":"2026-12-27 11:00:04","type":"call","summary":"legacy","detail":{"endpoint":"/v1/images/generations","model":"gpt-image-2.6","status":"success","channel_id":"ChatGPT"}}`,
	}
	if err := os.WriteFile(jsonlPath, []byte(strings.Join(jsonlRecords, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	memCalls := observability.NewCallRecorder()
	for _, item := range []struct {
		id, ts, ch, model string
	}{
		{"h-mix-detail", "2026-12-27 11:00:01", "  ChatGPT  ", "gpt-image-2.6"},
		{"h-mix-top", "2026-12-27 11:00:02", "ChatGPT", "gpt-image-2.6"},
		{"h-mix-vivify", "2026-12-27 11:00:03", "ViViFy", "vivify-flux"},
		{"h-mix-legacy", "2026-12-27 11:00:04", "CHATGPT", "gpt-image-2.6"},
	} {
		started, _ := memCalls.Start(context.Background(), observability.CallInfo{
			CallID: item.id, Time: item.ts, Endpoint: "/v1/images/generations", Model: item.model, ChannelID: item.ch,
		})
		started.Complete(http.StatusOK, nil)
	}

	for _, b := range []struct {
		name    string
		handler http.Handler
	}{
		{"sql", NewWithOptions(Options{Config: cfgStore, LogsRepo: sqlLogs})},
		{"jsonl", NewWithOptions(Options{Config: cfgStore, LogsPath: jsonlPath})},
		{"memory", NewWithOptions(Options{Config: cfgStore, Calls: memCalls})},
	} {
		t.Run("logs_mixed_"+b.name, func(t *testing.T) {
			rec, payload := opsGet(t, b.handler, "/api/logs?channel=chatgpt&limit=20&offset=0", "test-admin")
			if rec.Code != http.StatusOK {
				t.Fatalf("%s status=%d body=%s", b.name, rec.Code, rec.Body.String())
			}
			if int(payload["total"].(float64)) != 3 {
				t.Fatalf("%s chatgpt total=%v want=3 (body=%s)", b.name, payload["total"], rec.Body.String())
			}
			recViv, payloadViv := opsGet(t, b.handler, "/api/logs?channel=vivify&limit=20&offset=0", "test-admin")
			if recViv.Code != http.StatusOK || int(payloadViv["total"].(float64)) != 1 {
				t.Fatalf("%s vivify status=%d total=%v want=1", b.name, recViv.Code, payloadViv["total"])
			}
		})
	}

	// ---- Part B: /api/images SQL vs Memory 混合大小写 + Extra["channel"] + 空渠道与越界分页对齐 ----
	sqlCat, err := media.NewSQLCatalog(sqlStore)
	if err != nil {
		t.Fatal(err)
	}
	sqlTags, err := media.NewSQLTagStore(sqlStore)
	if err != nil {
		t.Fatal(err)
	}
	memCat := media.NewMemoryCatalog()
	memTags := media.NewMemoryTagStore()

	seedMedia := []media.MediaMetadata{
		{
			Rel: "2026/12/27/m1_mixed.png", Size: 111, CreatedAt: "2026-12-27 12:00:01", MTime: 1766808001, Date: "2026-12-27",
			Type: media.TypeImage, Local: true, ChannelID: "  ChatGPT  ",
		},
		{
			Rel: "2026/12/27/m2_extra.png", Size: 222, CreatedAt: "2026-12-27 12:00:02", MTime: 1766808002, Date: "2026-12-27",
			Type: media.TypeImage, Local: true, Extra: map[string]any{"channel": "ChatGPT"},
		},
		{
			Rel: "2026/12/27/m3_vivify.png", Size: 333, CreatedAt: "2026-12-27 12:00:03", MTime: 1766808003, Date: "2026-12-27",
			Type: media.TypeImage, Local: true, Extra: map[string]any{"channel_id": "ViViFy"},
		},
	}
	for _, item := range seedMedia {
		if err := sqlCat.Upsert(item); err != nil {
			t.Fatal(err)
		}
		if err := memCat.Upsert(item); err != nil {
			t.Fatal(err)
		}
	}
	// 直接写入存量混合大小写行 "ChatGPT" 到 SQL 与 Memory
	legacyRel := "2026/12/27/m4_legacy.png"
	if err := sqlStore.DB().Create(&storage.GalleryItemRow{
		RelHash: storage.HashKeySHA256(legacyRel), Rel: legacyRel, Filename: "m4_legacy.png",
		MediaType: string(media.TypeImage), DateStr: "2026-12-27", SizeBytes: 444,
		ChannelID: "ChatGPT", StorageMode: "local", LocalAvailable: true,
		ReplicaStatus: media.ReplicaStatusAvailable, Version: 1,
		CreatedAtStr: "2026-12-27 12:00:04", MTimeS: 1766808004, ExtraJSON: storage.JSONText(`{}`),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := memCat.Upsert(media.MediaMetadata{
		Rel: legacyRel, Size: 444, CreatedAt: "2026-12-27 12:00:04", MTime: 1766808004, Date: "2026-12-27",
		Type: media.TypeImage, Local: true, ChannelID: "ChatGPT",
	}); err != nil {
		t.Fatal(err)
	}

	sqlGalleryHandler := galleryTestHandler(t, nil, &media.Gallery{Catalog: sqlCat, Tags: sqlTags})
	memGalleryHandler := galleryTestHandler(t, nil, &media.Gallery{Catalog: memCat, Tags: memTags})

	fetchGallery := func(h http.Handler, q string) media.GalleryResponse {
		t.Helper()
		req := newAdminAuthedRequest(t, h, "test-admin", http.MethodGet, "/api/images?"+q, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/images?%s status=%d body=%s", q, rec.Code, rec.Body.String())
		}
		return decodeGalleryResponse(t, rec.Body.Bytes())
	}

	// 1. 混合大小写 + Extra["channel"] + 存量 "ChatGPT" 行：共 3 条
	gotSQL := fetchGallery(sqlGalleryHandler, "channel=chatgpt&limit=24&offset=0")
	gotMem := fetchGallery(memGalleryHandler, "channel=chatgpt&limit=24&offset=0")
	if gotSQL.Total != 3 || gotMem.Total != 3 || gotSQL.TotalSize != 777 || gotMem.TotalSize != 777 {
		t.Fatalf("mixed gallery total/size mismatch: SQL=(%d,%d) MEM=(%d,%d)", gotSQL.Total, gotSQL.TotalSize, gotMem.Total, gotMem.TotalSize)
	}

	// 2. 非空结果越界 offset=96（共 3 条、每页 2 条 -> 归位末页 page=2, page_count=2, offset=2, 1 条）
	oobSQL := fetchGallery(sqlGalleryHandler, "channel=chatgpt&limit=2&offset=96")
	oobMem := fetchGallery(memGalleryHandler, "channel=chatgpt&limit=2&offset=96")
	if oobSQL.Total != 3 || oobSQL.Page != 2 || oobSQL.PageCount != 2 || oobSQL.Offset != 2 || oobSQL.HasMore || len(oobSQL.Items) != 1 {
		t.Fatalf("SQL OOB /api/images = %+v", oobSQL)
	}
	if oobSQL.Total != oobMem.Total || oobSQL.Page != oobMem.Page || oobSQL.PageCount != oobMem.PageCount ||
		oobSQL.Offset != oobMem.Offset || oobSQL.HasMore != oobMem.HasMore || len(oobSQL.Items) != len(oobMem.Items) {
		t.Fatalf("OOB /api/images SQL vs Mem mismatch:\nSQL=%+v\nMEM=%+v", oobSQL, oobMem)
	}

	// 3. 空渠道结果集（igly 无数据）带越界 offset=48 -> SQL 与 Memory 均返回 page=1, page_count=1, offset=0, limit=24, has_more=false
	emptySQL := fetchGallery(sqlGalleryHandler, "channel=igly&limit=24&offset=48")
	emptyMem := fetchGallery(memGalleryHandler, "channel=igly&limit=24&offset=48")
	for _, pair := range []struct {
		name string
		resp media.GalleryResponse
	}{{"sql", emptySQL}, {"mem", emptyMem}} {
		r := pair.resp
		if r.Total != 0 || r.Page != 1 || r.PageCount != 1 || r.Offset != 0 || r.Limit != 24 || r.PageSize != 24 || r.HasMore || len(r.Items) != 0 {
			t.Fatalf("%s empty /api/images pagination = %+v", pair.name, r)
		}
		if r.Page > r.PageCount {
			t.Fatalf("%s violated page <= page_count: %d > %d", pair.name, r.Page, r.PageCount)
		}
	}
	if !reflect.DeepEqual(emptySQL, emptyMem) {
		t.Fatalf("empty /api/images SQL vs Mem diverged:\nSQL=%+v\nMEM=%+v", emptySQL, emptyMem)
	}
}

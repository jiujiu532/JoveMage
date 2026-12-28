package media

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/storage"
)

type spyDenyRemoteStore struct {
	calls atomic.Int32
}

func (s *spyDenyRemoteStore) TestConnection(context.Context, RemoteNode) (RemoteTestResult, error) {
	s.calls.Add(1)
	return RemoteTestResult{}, fmt.Errorf("unexpected remote TestConnection during gallery list")
}
func (s *spyDenyRemoteStore) Put(context.Context, RemoteNode, string, []byte, string) error {
	s.calls.Add(1)
	return fmt.Errorf("unexpected remote Put during gallery list")
}
func (s *spyDenyRemoteStore) Head(context.Context, RemoteNode, string) (RemoteObjectInfo, bool, error) {
	s.calls.Add(1)
	return RemoteObjectInfo{}, false, fmt.Errorf("unexpected remote Head during gallery list")
}
func (s *spyDenyRemoteStore) Get(context.Context, RemoteNode, string, int64) ([]byte, RemoteObjectInfo, error) {
	s.calls.Add(1)
	return nil, RemoteObjectInfo{}, fmt.Errorf("unexpected remote Get during gallery list")
}
func (s *spyDenyRemoteStore) VerifyIntegrity(context.Context, RemoteNode, string, int64, string) (RemoteVerifyResult, error) {
	s.calls.Add(1)
	return RemoteVerifyResult{}, fmt.Errorf("unexpected remote VerifyIntegrity during gallery list")
}
func (s *spyDenyRemoteStore) Delete(context.Context, RemoteNode, string) (bool, error) {
	s.calls.Add(1)
	return false, fmt.Errorf("unexpected remote Delete during gallery list")
}

func makeP5PNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// TestP5ChannelFilterGallerySQLMemoryJSONParityAndExplainPlan 验证图库按 channel_id 先过滤再聚合分页：
//   - 49 张 chatgpt + 49 张其他渠道（vivify/igly）交替混排 + 4 张无归属记录（含 chatgpt 文件名/标签/模型）；
//   - 24 张/页 -> 第 1 页 24 张、第 2 页第 25-48 张、末页第 3 页 1 张且 has_more=false；
//   - counts / total_size 仅统计匹配集合，SQLCatalog.CountItems 全局总数保持 102；
//   - SQLCatalog、MemoryCatalog 与 JSONCatalog（含结构化 channel/channel_id）结果一致；
//   - 查询不触发任何 WebDAV 远端 I/O；记录 SQLite EXPLAIN QUERY PLAN 观察。
func TestP5ChannelFilterGallerySQLMemoryJSONParityAndExplainPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestMediaSQLStore(t)

	sqlCat, err := NewSQLCatalog(store)
	if err != nil {
		t.Fatal(err)
	}
	sqlTags, err := NewSQLTagStore(store)
	if err != nil {
		t.Fatal(err)
	}
	memCat := NewMemoryCatalog()
	memTags := NewMemoryTagStore()

	baseTime := time.Date(2026, 12, 25, 9, 0, 0, 0, beijing)
	var expectedChatGPT []string
	var expectedChatGPT26 []string
	var expectedChatGPTFeatured []string
	var expectedChatGPTCounts Counts
	var expectedChatGPTSize int64

	seq := 0
	seedItem := func(channel string, idx int) {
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

		mType := TypeImage
		ext := ".png"
		if channel == "chatgpt" && idx == 4 {
			mType = TypeVideo
			ext = ".mp4"
		} else if channel == "chatgpt" && idx == 8 {
			mType = TypeMusic
			ext = ".mp3"
		}

		prefix := channel
		if prefix == "" {
			prefix = "chatgpt_unattributed"
		}
		rel := fmt.Sprintf("%s/%03d_%s%s", datePath, seq, prefix, ext)
		size := int64(2048 + seq*17)
		item := MediaMetadata{
			Rel:          rel,
			Size:         size,
			CreatedAt:    ts.Format("2006-01-02 15:04:05"),
			MTime:        ts.Unix(),
			Date:         dateStr,
			Type:         mType,
			Local:        true,
			WebDAV:       idx%4 == 0,
			WebDAVNodeID: "node-1",
			ChannelID:    channel,
			Model:        "gpt-image-2.6",
			Operation:    "generate",
			TaskID:       fmt.Sprintf("task-%03d", seq),
		}
		if err := sqlCat.Upsert(item); err != nil {
			t.Fatalf("SQLCatalog.Upsert(%s): %v", rel, err)
		}
		if err := memCat.Upsert(item); err != nil {
			t.Fatalf("MemoryCatalog.Upsert(%s): %v", rel, err)
		}

		var itemTags []string
		if idx%3 == 0 {
			itemTags = append(itemTags, "featured")
		}
		if channel == "" {
			itemTags = append(itemTags, "chatgpt")
		}
		if len(itemTags) > 0 {
			if _, err := sqlTags.Set(rel, itemTags); err != nil {
				t.Fatal(err)
			}
			if _, err := memTags.Set(rel, itemTags); err != nil {
				t.Fatal(err)
			}
		}

		if channel == "chatgpt" {
			expectedChatGPT = append(expectedChatGPT, rel)
			expectedChatGPTCounts.All++
			switch mType {
			case TypeVideo:
				expectedChatGPTCounts.Video++
			case TypeMusic:
				expectedChatGPTCounts.Music++
			default:
				expectedChatGPTCounts.Image++
			}
			expectedChatGPTSize += size
			if dateStr == "2026-12-26" {
				expectedChatGPT26 = append(expectedChatGPT26, rel)
			}
			if idx%3 == 0 {
				expectedChatGPTFeatured = append(expectedChatGPTFeatured, rel)
			}
		}
	}

	for i := 0; i < 49; i++ {
		seedItem("chatgpt", i)
		if i%2 == 0 {
			seedItem("vivify", i)
		} else {
			seedItem("igly", i)
		}
		if i == 5 || i == 17 || i == 29 || i == 41 {
			seedItem("", i)
		}
	}

	reverse := func(in []string) []string {
		out := make([]string, len(in))
		for i := range in {
			out[i] = in[len(in)-1-i]
		}
		return out
	}
	expectedChatGPT = reverse(expectedChatGPT)
	expectedChatGPT26 = reverse(expectedChatGPT26)
	expectedChatGPTFeatured = reverse(expectedChatGPTFeatured)

	spyRemote := &spyDenyRemoteStore{}
	replicas, err := NewReplicaManager(ReplicaManagerConfig{
		Catalog: sqlCat,
		Remote:  spyRemote,
		StorageConfig: func() config.ImageStorageConfig {
			return config.ParseImageStorageConfig(nil)
		},
	})
	if err != nil {
		t.Fatalf("NewReplicaManager failed: %v", err)
	}
	sqlGallery := Gallery{Catalog: sqlCat, Tags: sqlTags, Replicas: replicas}
	memGallery := Gallery{Catalog: memCat, Tags: memTags, Replicas: replicas}
	fixedNow := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)

	// 第 1 页（24）、第 2 页（25-48）、末页第 3 页（49，1 条）
	for _, tc := range []struct {
		name        string
		offset      int
		wantPage    int
		wantHasMore bool
		wantRels    []string
	}{
		{"page1", 0, 1, true, expectedChatGPT[0:24]},
		{"page2", 24, 2, true, expectedChatGPT[24:48]},
		{"page3", 48, 3, false, expectedChatGPT[48:49]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := ListQuery{Channel: "chatgpt", Limit: 24, Offset: tc.offset, Now: fixedNow}
			gotSQL, err := sqlGallery.ListStrict(ctx, q)
			if err != nil {
				t.Fatalf("SQL ListStrict failed: %v", err)
			}
			gotMem, err := memGallery.ListStrict(ctx, q)
			if err != nil {
				t.Fatalf("Mem ListStrict failed: %v", err)
			}
			for _, pair := range []struct {
				name string
				resp GalleryResponse
			}{{"sql", gotSQL}, {"mem", gotMem}} {
				r := pair.resp
				if r.Total != 49 || r.TotalSize != expectedChatGPTSize || r.Counts != expectedChatGPTCounts {
					t.Fatalf("%s summary mismatch: total=%d size=%d counts=%+v (want 49 / %d / %+v)",
						pair.name, r.Total, r.TotalSize, r.Counts, expectedChatGPTSize, expectedChatGPTCounts)
				}
				if r.Page != tc.wantPage || r.PageCount != 3 || r.HasMore != tc.wantHasMore {
					t.Fatalf("%s page mismatch: page=%d/%d hasMore=%v", pair.name, r.Page, r.PageCount, r.HasMore)
				}
				if len(r.Items) != len(tc.wantRels) {
					t.Fatalf("%s items len=%d want=%d", pair.name, len(r.Items), len(tc.wantRels))
				}
				for i, wantRel := range tc.wantRels {
					if r.Items[i].Rel != wantRel || r.Items[i].ChannelID != "chatgpt" {
						t.Fatalf("%s item[%d]=(%s,%s) want=(%s,chatgpt)", pair.name, i, r.Items[i].Rel, r.Items[i].ChannelID, wantRel)
					}
				}
			}
			if !reflect.DeepEqual(gotSQL.Counts, gotMem.Counts) || gotSQL.Total != gotMem.Total || gotSQL.TotalSize != gotMem.TotalSize {
				t.Fatalf("SQL vs Mem mismatch: SQL=%+v MEM=%+v", gotSQL, gotMem)
			}
		})
	}

	// 叠加日期与标签筛选 + SQL/Mem 一致
	dateSQL, err := sqlGallery.ListStrict(ctx, ListQuery{Channel: "chatgpt", StartDate: "2026-12-26", EndDate: "2026-12-26", Limit: 50, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	dateMem, _ := memGallery.ListStrict(ctx, ListQuery{Channel: "chatgpt", StartDate: "2026-12-26", EndDate: "2026-12-26", Limit: 50, Now: fixedNow})
	if dateSQL.Total != len(expectedChatGPT26) || dateMem.Total != len(expectedChatGPT26) {
		t.Fatalf("date filter total sql=%d mem=%d want=%d", dateSQL.Total, dateMem.Total, len(expectedChatGPT26))
	}

	tagSQL, err := sqlGallery.ListStrict(ctx, ListQuery{Channel: "chatgpt", Tag: "featured", Limit: 50, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	tagMem, _ := memGallery.ListStrict(ctx, ListQuery{Channel: "chatgpt", Tag: "featured", Limit: 50, Now: fixedNow})
	if tagSQL.Total != len(expectedChatGPTFeatured) || tagMem.Total != len(expectedChatGPTFeatured) {
		t.Fatalf("tag filter total sql=%d mem=%d want=%d", tagSQL.Total, tagMem.Total, len(expectedChatGPTFeatured))
	}

	// 省略与 all 包含全部 102 条（含 4 条未归属记录），全局 CountItems 恒为 102
	for _, ch := range []string{"", "all", "ALL"} {
		allSQL, err := sqlGallery.ListStrict(ctx, ListQuery{Channel: ch, Limit: 24, Now: fixedNow})
		if err != nil {
			t.Fatal(err)
		}
		if allSQL.Total != 102 {
			t.Fatalf("channel=%q total=%d want=102", ch, allSQL.Total)
		}
	}
	globalCount, err := sqlCat.CountItems(ctx)
	if err != nil || globalCount != 102 {
		t.Fatalf("SQLCatalog.CountItems = %d, err=%v (want 102)", globalCount, err)
	}
	if spyRemote.calls.Load() != 0 {
		t.Fatalf("gallery list triggered %d WebDAV remote calls (must be 0)", spyRemote.calls.Load())
	}

	// 验证 JSONCatalog 读路径可按结构化 channel / channel_id 筛选且不按文件名/模型猜测
	jsonIndexPath := filepath.Join(t.TempDir(), "image_index.json")
	jsonRaw := `{
		"items": {
			"2026/12/27/by_channel_id.png": {"rel":"2026/12/27/by_channel_id.png","size":10,"created_at":"2026-12-27 10:00:03","date":"2026-12-27","channel_id":"chatgpt"},
			"2026/12/27/by_channel.png": {"rel":"2026/12/27/by_channel.png","size":20,"created_at":"2026-12-27 10:00:02","date":"2026-12-27","channel":"chatgpt"},
			"2026/12/27/chatgpt_unattributed.png": {"rel":"2026/12/27/chatgpt_unattributed.png","size":30,"created_at":"2026-12-27 10:00:01","date":"2026-12-27","model":"gpt-image-2.6"}
		}
	}`
	if err := os.WriteFile(jsonIndexPath, []byte(jsonRaw), 0o600); err != nil {
		t.Fatal(err)
	}
	jsonCat, err := OpenJSONCatalog(jsonIndexPath)
	if err != nil {
		t.Fatal(err)
	}
	jsonGal := Gallery{Catalog: jsonCat}
	jsonFiltered := jsonGal.List(ListQuery{Channel: "chatgpt", Now: fixedNow})
	if jsonFiltered.Total != 2 || jsonFiltered.TotalSize != 30 {
		t.Fatalf("JSONCatalog channel filter = total:%d size:%d (want 2 / 30)", jsonFiltered.Total, jsonFiltered.TotalSize)
	}
	jsonAll := jsonGal.List(ListQuery{Channel: "all", Now: fixedNow})
	if jsonAll.Total != 3 {
		t.Fatalf("JSONCatalog all = %d (want 3)", jsonAll.Total)
	}

	// 记录 SQLite EXPLAIN QUERY PLAN（验证跨库参数化查询不改 schema/索引）
	type explainRow struct {
		ID      int    `gorm:"column:id"`
		Parent  int    `gorm:"column:parent"`
		NotUsed int    `gorm:"column:notused"`
		Detail  string `gorm:"column:detail"`
	}
	var plan []explainRow
	rawSQL := "EXPLAIN QUERY PLAN SELECT * FROM " + storage.TableGalleryItems +
		" WHERE LOWER(channel_id) = ? ORDER BY mtime_s DESC, created_at_str DESC, rel DESC LIMIT 24 OFFSET 24"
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
	t.Logf("SQLite EXPLAIN QUERY PLAN (jm_gallery_items LOWER(channel_id)): %s", strings.Join(lines, " | "))
}

// TestP5ChannelFilterGalleryMixedCaseExtraChannelAndEmptyPagination 回归验证：
//   - metadataToGalleryRow 通过 mediaItemChannelID 保留 ChannelID / Provenance.ChannelID / Extra["channel_id"] / Extra["channel"] 并小写规范化；
//   - 存量/恢复混合大小写行（如 "ChatGPT"）在 SQLCatalog.ListPage（LOWER(channel_id) = ?）与 MemoryCatalog 均一致命中；
//   - StartDate / EndDate 空白裁剪在 SQL 与内存图库表现一致；
//   - 空结果集（total == 0）与越界 offset 分页在 SQL 与内存图库均统一对齐 page=1/offset=0 且 page <= page_count。
func TestP5ChannelFilterGalleryMixedCaseExtraChannelAndEmptyPagination(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestMediaSQLStore(t)

	sqlCat, err := NewSQLCatalog(store)
	if err != nil {
		t.Fatal(err)
	}
	sqlTags, err := NewSQLTagStore(store)
	if err != nil {
		t.Fatal(err)
	}
	memCat := NewMemoryCatalog()
	memTags := NewMemoryTagStore()

	fixedNow := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)

	seedItems := []MediaMetadata{
		{
			Rel:       "2026/12/27/01_mixed_direct.png",
			Size:      100,
			CreatedAt: "2026-12-27 10:00:01",
			MTime:     1766800801,
			Date:      "2026-12-27",
			Type:      TypeImage,
			Local:     true,
			ChannelID: "  ChatGPT  ",
		},
		{
			Rel:       "2026/12/27/02_extra_channel.png",
			Size:      200,
			CreatedAt: "2026-12-27 10:00:02",
			MTime:     1766800802,
			Date:      "2026-12-27",
			Type:      TypeImage,
			Local:     true,
			Extra:     map[string]any{"channel": "  ChatGPT  "},
		},
		{
			Rel:        "2026/12/27/03_provenance_channel.png",
			Size:       300,
			CreatedAt:  "2026-12-27 10:00:03",
			MTime:      1766800803,
			Date:       "2026-12-27",
			Type:       TypeImage,
			Local:      true,
			Provenance: Provenance{ChannelID: "CHATGPT"},
		},
		{
			Rel:       "2026/12/27/04_extra_channel_id_vivify.png",
			Size:      400,
			CreatedAt: "2026-12-27 10:00:04",
			MTime:     1766800804,
			Date:      "2026-12-27",
			Type:      TypeImage,
			Local:     true,
			Extra:     map[string]any{"channel_id": "ViViFy"},
		},
		{
			Rel:       "2026/12/26/05_chatgpt_unattributed.png",
			Size:      500,
			CreatedAt: "2026-12-26 10:00:05",
			MTime:     1766714405,
			Date:      "2026-12-26",
			Type:      TypeImage,
			Local:     true,
			Model:     "gpt-image-2.6",
		},
	}

	for _, item := range seedItems {
		if err := sqlCat.Upsert(item); err != nil {
			t.Fatalf("SQLCatalog.Upsert(%s): %v", item.Rel, err)
		}
		if err := memCat.Upsert(item); err != nil {
			t.Fatalf("MemoryCatalog.Upsert(%s): %v", item.Rel, err)
		}
	}
	if _, err := sqlTags.Set("2026/12/26/05_chatgpt_unattributed.png", []string{"chatgpt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := memTags.Set("2026/12/26/05_chatgpt_unattributed.png", []string{"chatgpt"}); err != nil {
		t.Fatal(err)
	}

	// 验证落盘到 jm_gallery_items 的 channel_id 已正确提取且规范小写（不按文件名/模型/标签猜测）
	wantStored := map[string]string{
		"2026/12/27/01_mixed_direct.png":          "chatgpt",
		"2026/12/27/02_extra_channel.png":         "chatgpt",
		"2026/12/27/03_provenance_channel.png":    "chatgpt",
		"2026/12/27/04_extra_channel_id_vivify.png": "vivify",
		"2026/12/26/05_chatgpt_unattributed.png":  "",
	}
	for rel, wantCh := range wantStored {
		var row storage.GalleryItemRow
		if err := store.DB().Where("rel_hash = ?", storage.HashKeySHA256(rel)).First(&row).Error; err != nil {
			t.Fatalf("load gallery row %s failed: %v", rel, err)
		}
		if row.ChannelID != wantCh {
			t.Fatalf("stored gallery row %s channel_id = %q, want %q", rel, row.ChannelID, wantCh)
		}
	}

	// 直接写入存量/恢复混合大小写行（"ChatGPT"），绕过 Upsert 规范化，确保 LOWER(channel_id) = ? 受测。
	legacyRel := "2026/12/27/06_legacy_mixed_case.png"
	legacyRow := storage.GalleryItemRow{
		RelHash:        storage.HashKeySHA256(legacyRel),
		Rel:            legacyRel,
		Filename:       "06_legacy_mixed_case.png",
		MediaType:      string(TypeImage),
		DateStr:        "2026-12-27",
		SizeBytes:      600,
		ChannelID:      "ChatGPT",
		StorageMode:    "local",
		LocalAvailable: true,
		ReplicaStatus:  ReplicaStatusAvailable,
		Version:        1,
		CreatedAtStr:   "2026-12-27 10:00:06",
		MTimeS:         1766800806,
		ExtraJSON:      storage.JSONText(`{}`),
	}
	if err := store.DB().Create(&legacyRow).Error; err != nil {
		t.Fatalf("insert legacy mixed-case gallery row failed: %v", err)
	}
	var checkLegacy storage.GalleryItemRow
	if err := store.DB().Where("rel_hash = ?", legacyRow.RelHash).First(&checkLegacy).Error; err != nil {
		t.Fatal(err)
	}
	if checkLegacy.ChannelID != "ChatGPT" {
		t.Fatalf("expected raw legacy gallery channel_id 'ChatGPT', got %q", checkLegacy.ChannelID)
	}
	if err := memCat.Upsert(MediaMetadata{
		Rel:       legacyRel,
		Size:      600,
		CreatedAt: "2026-12-27 10:00:06",
		MTime:     1766800806,
		Date:      "2026-12-27",
		Type:      TypeImage,
		Local:     true,
		ChannelID: "ChatGPT",
	}); err != nil {
		t.Fatal(err)
	}

	sqlGallery := Gallery{Catalog: sqlCat, Tags: sqlTags}
	memGallery := Gallery{Catalog: memCat, Tags: memTags}

	// 1. chatgpt 命中全部 4 条（含 Extra["channel"] 与存量 "ChatGPT" 行），且 SQL/Memory 完全一致
	qChatGPT := ListQuery{Channel: "chatgpt", Limit: 24, Offset: 0, Now: fixedNow}
	gotSQL, err := sqlGallery.ListStrict(ctx, qChatGPT)
	if err != nil {
		t.Fatalf("SQL ListStrict(chatgpt) failed: %v", err)
	}
	gotMem, err := memGallery.ListStrict(ctx, qChatGPT)
	if err != nil {
		t.Fatalf("Mem ListStrict(chatgpt) failed: %v", err)
	}
	if gotSQL.Total != 4 || gotMem.Total != 4 || gotSQL.TotalSize != 1200 || gotMem.TotalSize != 1200 {
		t.Fatalf("chatgpt parity mismatch: SQL=(total=%d,size=%d) MEM=(total=%d,size=%d)",
			gotSQL.Total, gotSQL.TotalSize, gotMem.Total, gotMem.TotalSize)
	}
	wantRels := []string{
		"2026/12/27/06_legacy_mixed_case.png",
		"2026/12/27/03_provenance_channel.png",
		"2026/12/27/02_extra_channel.png",
		"2026/12/27/01_mixed_direct.png",
	}
	for i, wantRel := range wantRels {
		if gotSQL.Items[i].Rel != wantRel || gotMem.Items[i].Rel != wantRel {
			t.Fatalf("item[%d] rel SQL=%q MEM=%q want=%q", i, gotSQL.Items[i].Rel, gotMem.Items[i].Rel, wantRel)
		}
	}

	// 2. vivify 命中 Extra["channel_id"] 写入行
	qVivify := ListQuery{Channel: "vivify", Limit: 24, Offset: 0, Now: fixedNow}
	vivSQL, err := sqlGallery.ListStrict(ctx, qVivify)
	if err != nil {
		t.Fatal(err)
	}
	vivMem, err := memGallery.ListStrict(ctx, qVivify)
	if err != nil {
		t.Fatal(err)
	}
	if vivSQL.Total != 1 || vivMem.Total != 1 || vivSQL.Items[0].Rel != "2026/12/27/04_extra_channel_id_vivify.png" {
		t.Fatalf("vivify Extra[channel_id] mismatch: SQL=%+v MEM=%+v", vivSQL, vivMem)
	}

	// 3. StartDate / EndDate 前后空白裁剪在 SQL 与 Memory 一致
	qDateSpace := ListQuery{
		Channel:   "chatgpt",
		StartDate: " 2026-12-27 ",
		EndDate:   " 2026-12-27 ",
		Limit:     24,
		Offset:    0,
		Now:       fixedNow,
	}
	dateSQL, err := sqlGallery.ListStrict(ctx, qDateSpace)
	if err != nil {
		t.Fatal(err)
	}
	dateMem, err := memGallery.ListStrict(ctx, qDateSpace)
	if err != nil {
		t.Fatal(err)
	}
	if dateSQL.Total != 4 || dateMem.Total != 4 {
		t.Fatalf("trimmed date query mismatch: SQL=%d MEM=%d want=4", dateSQL.Total, dateMem.Total)
	}

	// 4. 空结果集（total == 0）携带越界 offset -> SQL 与 Memory 均返回 page=1, page_count=1, offset=0, has_more=false
	for _, off := range []int{0, 24, 96} {
		qEmpty := ListQuery{Channel: "igly", Limit: 24, Offset: off, Now: fixedNow}
		emptySQL, err := sqlGallery.ListStrict(ctx, qEmpty)
		if err != nil {
			t.Fatalf("SQL empty query(offset=%d) failed: %v", off, err)
		}
		emptyMem, err := memGallery.ListStrict(ctx, qEmpty)
		if err != nil {
			t.Fatalf("Mem empty query(offset=%d) failed: %v", off, err)
		}
		for _, pair := range []struct {
			name string
			resp GalleryResponse
		}{{"sql", emptySQL}, {"mem", emptyMem}} {
			r := pair.resp
			if r.Total != 0 || r.Page != 1 || r.PageCount != 1 || r.Offset != 0 || r.Limit != 24 || r.PageSize != 24 || r.HasMore || len(r.Items) != 0 {
				t.Fatalf("%s empty(offset=%d) pagination = %+v, want total=0 page=1 page_count=1 offset=0 limit=24 has_more=false",
					pair.name, off, r)
			}
			if r.Page > r.PageCount {
				t.Fatalf("%s empty(offset=%d) violated page <= page_count: %d > %d", pair.name, off, r.Page, r.PageCount)
			}
		}
		if !reflect.DeepEqual(emptySQL, emptyMem) {
			t.Fatalf("empty(offset=%d) SQL vs Mem response diverged:\nSQL=%+v\nMEM=%+v", off, emptySQL, emptyMem)
		}
	}

	// 5. 非空结果集越界 offset -> SQL 与 Memory 均截断到末页并保持完全一致
	qOOB := ListQuery{Channel: "chatgpt", Limit: 2, Offset: 99, Now: fixedNow}
	oobSQL, err := sqlGallery.ListStrict(ctx, qOOB)
	if err != nil {
		t.Fatal(err)
	}
	oobMem, err := memGallery.ListStrict(ctx, qOOB)
	if err != nil {
		t.Fatal(err)
	}
	if oobSQL.Total != 4 || oobSQL.Page != 2 || oobSQL.PageCount != 2 || oobSQL.Offset != 2 || oobSQL.HasMore || len(oobSQL.Items) != 2 {
		t.Fatalf("SQL OOB pagination = %+v", oobSQL)
	}
	if oobMem.Total != oobSQL.Total || oobMem.Page != oobSQL.Page || oobMem.PageCount != oobSQL.PageCount ||
		oobMem.Offset != oobSQL.Offset || oobMem.HasMore != oobSQL.HasMore || len(oobMem.Items) != len(oobSQL.Items) {
		t.Fatalf("OOB SQL vs Mem mismatch:\nSQL=%+v\nMEM=%+v", oobSQL, oobMem)
	}
}

// TestP5ChannelFilterServiceExecutePreservesChannelID 回归验证 ImageService.Execute 在正常生图与失败日志写入中
// 完整保留 channel_id 到 SQLCatalog（jm_gallery_items）与 SQLLogsDomain（jm_call_logs），且可被按渠道精确筛选。
func TestP5ChannelFilterServiceExecutePreservesChannelID(t *testing.T) {
	ctx := context.Background()
	store := openTestMediaSQLStore(t)

	sqlCat, err := NewSQLCatalog(store)
	if err != nil {
		t.Fatal(err)
	}
	sqlTags, err := NewSQLTagStore(store)
	if err != nil {
		t.Fatal(err)
	}
	sqlExecStore, err := NewSQLExecutionStore(store)
	if err != nil {
		t.Fatal(err)
	}
	sqlLogs, err := logs.NewSQLLogsDomain(ctx, store, logs.SQLLogsConfig{
		QueueCapacity: 64,
		BatchSize:     8,
		FlushInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sqlLogs.Close(context.Background()) }()

	h := newServiceHarness(t, []map[string]any{
		{"id": "acc-chatgpt", "source_type": "web", "channel_id": "chatgpt", "access_token": "tok-p5-chatgpt", "status": "active", "quota": 10},
		{"id": "acc-vivify", "source_type": "vivify", "channel_id": "vivify", "session_token": "sess-p5-vivify", "status": "active", "quota": 10},
		{"id": "acc-igly", "source_type": "igly", "channel_id": "igly", "cookie": "igly=p5-cookie", "status": "active", "quota": 10},
	})
	h.gallery = Gallery{Blobs: h.gallery.Blobs, Catalog: sqlCat, Tags: sqlTags}

	pngBytes := makeP5PNG(t, 16, 16, color.RGBA{R: 30, G: 120, B: 220, A: 255})
	exec := ChannelExecutorFunc(func(_ context.Context, req ProviderRequest) (ProviderOutput, error) {
		if req.Model.ChannelID == "igly" {
			return ProviderOutput{}, &ProviderError{
				StatusCode: 502,
				Code:       ErrCodeUpstreamError,
				Message:    "simulated igly upstream failure",
			}
		}
		return ProviderOutput{
			UpstreamID:    "up-" + req.Model.ChannelID,
			OutboundCount: 1,
			Images: []ProviderImageOutput{
				{Bytes: pngBytes, ContentType: "image/png"},
			},
		}, nil
	})

	svc, err := NewImageService(ImageServiceConfig{
		ExecutionLedger: sqlExecStore,
		ResolveModel:    defaultTestModelResolver(),
		Executor:       exec,
		Pool:           h.pool,
		ProxyResolver:  h.proxyRes,
		Cooldown:       h.cooldown,
		Circuit:        h.circuit,
		Gallery:        h.gallery,
		CallLogs:       sqlLogs,
		Now:            h.clock.Now,
	})
	if err != nil {
		t.Fatalf("NewImageService failed: %v", err)
	}

	// 1. chatgpt 生成成功
	resChatGPT, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:      CallerAPIKey,
		CallerID:        "key-p5",
		AllowedChannels: []string{"chatgpt", "vivify", "igly"},
		Operation:       OpGenerate,
		Model:           "gpt-image-2",
		Prompt:          "sunset",
		N:               1,
		ResponseFormat:  "url",
	})
	if err != nil {
		t.Fatalf("chatgpt Execute failed: %v", err)
	}
	if resChatGPT.ChannelID != "chatgpt" || len(resChatGPT.SavedRels) != 1 {
		t.Fatalf("unexpected chatgpt result: %+v", resChatGPT)
	}

	// 2. vivify 生成成功
	h.clock.Advance(2 * time.Second)
	resVivify, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:      CallerAPIKey,
		CallerID:        "key-p5",
		AllowedChannels: []string{"chatgpt", "vivify", "igly"},
		Operation:       OpGenerate,
		Model:           "vivify-gpt-image-2",
		Prompt:          "mountain",
		N:               1,
		ResponseFormat:  "url",
	})
	if err != nil {
		t.Fatalf("vivify Execute failed: %v", err)
	}
	if resVivify.ChannelID != "vivify" || len(resVivify.SavedRels) != 1 {
		t.Fatalf("unexpected vivify result: %+v", resVivify)
	}

	// 3. igly 失败（写入失败调用日志）
	h.clock.Advance(2 * time.Second)
	if _, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:      CallerAPIKey,
		CallerID:        "key-p5",
		AllowedChannels: []string{"chatgpt", "vivify", "igly"},
		Operation:       OpGenerate,
		Model:           "igly-flux-1",
		Prompt:          "ocean",
		N:               1,
		ResponseFormat:  "url",
	}); err == nil {
		t.Fatal("expected simulated igly failure")
	}

	if err := sqlLogs.Flush(ctx); err != nil {
		t.Fatalf("sqlLogs.Flush failed: %v", err)
	}

	// 验证图库 SQL 读回保留了 channel_id 并支持按渠道精确过滤
	metaChatGPT, ok := sqlCat.Get(resChatGPT.SavedRels[0])
	if !ok || metaChatGPT.ChannelID != "chatgpt" {
		t.Fatalf("chatgpt catalog metadata lost channel_id: ok=%v meta=%+v", ok, metaChatGPT)
	}
	metaVivify, ok := sqlCat.Get(resVivify.SavedRels[0])
	if !ok || metaVivify.ChannelID != "vivify" {
		t.Fatalf("vivify catalog metadata lost channel_id: ok=%v meta=%+v", ok, metaVivify)
	}

	galChatGPT, err := h.gallery.ListStrict(ctx, ListQuery{Channel: "chatgpt", Limit: 24})
	if err != nil || galChatGPT.Total != 1 || galChatGPT.Items[0].Rel != resChatGPT.SavedRels[0] || galChatGPT.Items[0].ChannelID != "chatgpt" {
		t.Fatalf("gallery channel=chatgpt mismatch: err=%v resp=%+v", err, galChatGPT)
	}
	galVivify, err := h.gallery.ListStrict(ctx, ListQuery{Channel: "vivify", Limit: 24})
	if err != nil || galVivify.Total != 1 || galVivify.Items[0].Rel != resVivify.SavedRels[0] || galVivify.Items[0].ChannelID != "vivify" {
		t.Fatalf("gallery channel=vivify mismatch: err=%v resp=%+v", err, galVivify)
	}

	// 验证调用日志 SQL 读回保留了 channel_id 并支持按渠道+状态精确过滤
	logsChatGPT, err := sqlLogs.QueryLogs(ctx, logs.LogQuery{Channel: "chatgpt", Limit: 20})
	if err != nil || logsChatGPT.Total != 1 || logsChatGPT.Stats["success"] != 1 {
		t.Fatalf("logs channel=chatgpt mismatch: err=%v res=%+v", err, logsChatGPT)
	}
	logsVivify, err := sqlLogs.QueryLogs(ctx, logs.LogQuery{Channel: "vivify", Limit: 20})
	if err != nil || logsVivify.Total != 1 || logsVivify.Stats["success"] != 1 {
		t.Fatalf("logs channel=vivify mismatch: err=%v res=%+v", err, logsVivify)
	}
	logsIglyFailed, err := sqlLogs.QueryLogs(ctx, logs.LogQuery{Channel: "igly", Status: "failed", Limit: 20})
	if err != nil || logsIglyFailed.Total != 1 || logsIglyFailed.Stats["failed"] != 1 {
		t.Fatalf("logs channel=igly&status=failed mismatch: err=%v res=%+v", err, logsIglyFailed)
	}
}

//go:build dbintegration

package media

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit/p7plans"
)

func TestP7QueryPlans(t *testing.T) {
	p7plans.Run(t, func(t *testing.T, plans *p7plans.Plans) {
		checkP7Gallery(t, plans)
		checkP7Tasks(t, plans)
	})
}

func checkP7Gallery(t *testing.T, plans *p7plans.Plans) {
	rows := make([]storage.GalleryItemRow, p7plans.Rows)
	var want []string
	for i := range rows {
		// 组间文件名与时间反向，组内同一时间按 rel 倒序。
		rel, channel := fmt.Sprintf("2026/12/28/%03d-%02d.png", 999-i/16, i%16), p7plans.Channel(i)
		rows[i] = storage.GalleryItemRow{Rel: rel, RelHash: storage.HashKeySHA256(rel), ChannelID: channel,
			MTimeS: 1800000000 + int64(i/16), CreatedAtStr: "2026-12-28 10:00:00", SizeBytes: 1024, ExtraJSON: "{}"}
		if strings.EqualFold(channel, "chatgpt") {
			want = append(want, rel)
		}
	}
	plans.Seed(t, storage.TableGalleryItems, &rows)
	slices.Reverse(want)
	catalog, err := NewSQLCatalog(plans.Store)
	if err != nil {
		t.Fatal("gallery initialization failed")
	}
	const size = 24
	for offset := 0; offset < len(want); offset += size {
		page, err := catalog.ListPage(t.Context(), ListQuery{Channel: " ChAtGPT ", Limit: size, Offset: offset})
		end := min(offset+size, len(want))
		if err != nil || page.Total != len(want) || page.Counts.Image != len(want) || page.TotalSize != int64(len(want)*1024) ||
			page.HasMore != (end < len(want)) || len(page.Items) != end-offset {
			t.Fatalf("gallery page mismatch at offset=%d", offset)
		}
		for i, item := range page.Items {
			if item.Rel != want[offset+i] {
				t.Fatalf("gallery order mismatch at position=%d", offset+i)
			}
		}
		if offset == size {
			plans.Report(t, "gallery_channel", storage.TableGalleryItems, size, offset)
		}
	}
}

func checkP7Tasks(t *testing.T, plans *p7plans.Plans) {
	const now = 1800000000
	const pending = string(ExecStatusPendingVerification)
	rows := make([]storage.ImageTaskRow, p7plans.Rows)
	var all, channel, status, early, due []string
	for i := range rows {
		id := fmt.Sprintf("task-%05d", i)
		row := storage.ImageTaskRow{TaskID: id, Status: string(ExecStatusSucceeded), SavedImagesJSON: "[]",
			ChannelID: strings.ToLower(p7plans.Channel(i)), CreatedAtS: now - 1000 + int64(i/16)}
		// 混入未排期、未来、非待核验任务，并使到期时间与插入顺序交错。
		switch i % 256 {
		case 0:
			row.Status, row.RecoveryNextAtS = pending, now
			due = append(due, id)
		case 1:
			row.Status, row.RecoveryNextAtS = pending, now-1
			early = append(early, id)
		case 2:
			row.Status = pending
		case 3:
			row.Status, row.RecoveryNextAtS = pending, now+1
		case 4:
			row.RecoveryNextAtS = now - 2
		}
		rows[i] = row
		all = append(all, id)
		if row.ChannelID == "chatgpt" {
			channel = append(channel, id)
		}
		if row.Status == pending {
			status = append(status, id)
		}
	}
	// 交换最早两组，保留各组内部顺序；第二组无到期项。
	for i := range 16 {
		rows[i], rows[i+16] = rows[i+16], rows[i]
	}
	plans.Seed(t, storage.TableImageTasks, &rows)
	reader, err := NewSQLImageTaskReader(plans.Store)
	if err != nil {
		t.Fatal("task reader initialization failed")
	}
	const size = 20
	for _, tc := range []struct {
		name  string
		query ImageTaskListQuery
		want  []string
	}{
		{"tasks_created", ImageTaskListQuery{}, all},
		{"tasks_channel", ImageTaskListQuery{ChannelID: " ChAtGPT "}, channel},
		{"tasks_status", ImageTaskListQuery{Status: pending}, status},
	} {
		slices.Reverse(tc.want)
		for _, page := range []int{1, 2, (len(tc.want) + size - 1) / size} {
			tc.query.Page, tc.query.PageSize = page, size
			result, err := reader.ListImageTasks(t.Context(), tc.query)
			offset := (page - 1) * size
			if err != nil || result.Total != int64(len(tc.want)) || len(result.Items) != min(size, len(tc.want)-offset) {
				t.Fatalf("%s page mismatch at page=%d", tc.name, page)
			}
			for i, item := range result.Items {
				if item.TaskID != tc.want[offset+i] {
					t.Fatalf("%s order mismatch at position=%d", tc.name, offset+i)
				}
			}
			if page == 2 {
				plans.Report(t, tc.name, storage.TableImageTasks, size, offset)
			}
		}
	}
	ledger, err := NewSQLExecutionStore(plans.Store)
	if err != nil {
		t.Fatal("task ledger initialization failed")
	}
	want := append(early, due...)
	for _, limit := range []int{size, len(want) + 1} {
		got, err := ledger.ClaimDueRecoveryTasks(t.Context(), now, limit)
		if err != nil || len(got) != min(limit, len(want)) {
			t.Fatalf("due task count mismatch at limit=%d", limit)
		}
		for i, item := range got {
			if item.TaskID != want[i] {
				t.Fatalf("due task order mismatch at position=%d", i)
			}
		}
		if limit == size {
			plans.Report(t, "recovery_due", storage.TableImageTasks, limit, 0)
		}
	}
}

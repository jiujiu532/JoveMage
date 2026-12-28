//go:build dbintegration

package logs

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
		rows := make([]storage.CallLogRow, p7plans.Rows)
		var want []string
		for i := range rows {
			id, channel := fmt.Sprintf("log-%05d", i), p7plans.Channel(i)
			// 直接插入存量行，保留原大小写；相同时间下按自增序号倒序。
			rows[i] = storage.CallLogRow{LogID: id, LogIDHash: storage.HashKeySHA256(id), ChannelID: channel,
				CreatedAtMs: 1800000000000 + int64(i/16), StatusBucket: "success", DetailJSON: "{}"}
			if strings.EqualFold(channel, "chatgpt") {
				want = append(want, id)
			}
		}
		// 最早一组放到最后插入，避免仅按 seq_id 倒序也能通过。
		rows = append(rows[16:], rows[:16]...)
		plans.Seed(t, storage.TableCallLogs, &rows)
		slices.Reverse(want)
		domain, err := NewSQLLogsDomain(t.Context(), plans.Store, SQLLogsConfig{})
		if err != nil {
			t.Fatal("log repository initialization failed")
		}
		defer domain.Close(t.Context())
		const size = 20
		for offset := 0; offset < len(want); offset += size {
			page, err := domain.QueryLogs(t.Context(), LogQuery{Channel: " ChAtGPT ", Offset: offset, Limit: size})
			end := min(offset+size, len(want))
			if err != nil || page.Total != len(want) || page.Stats["success"] != len(want) || page.HasMore != (end < len(want)) || len(page.Items) != end-offset {
				t.Fatalf("log page mismatch at offset=%d", offset)
			}
			for i, item := range page.Items {
				if item["id"] != want[offset+i] {
					t.Fatalf("log order mismatch at position=%d", offset+i)
				}
			}
			if offset == size {
				plans.Report(t, "logs_channel", storage.TableCallLogs, size, offset)
			}
		}
	})
}

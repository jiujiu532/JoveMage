package logs

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

func openTestLogsSQLStore(t *testing.T, dbPath, instanceID string, mode storage.OpenMode) *storage.SQLStore {
	t.Helper()
	store, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       mode,
		InstanceID: instanceID,
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatalf("OpenSQL(%v) failed: %v", mode, err)
	}
	return store
}

func newTestSQLLogsStore(t *testing.T) *storage.SQLStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), storage.DefaultSQLiteFileName)
	store := openTestLogsSQLStore(t, dbPath, "jm_logs_test_01", storage.OpenModeInitializeFresh)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s after %v", desc, timeout)
}

func TestSQLLogsBatchSizeFlushAndChunkSplitting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	var chunkSizesMu sync.Mutex
	var chunkSizes []int

	domain, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		QueueCapacity: 512,
		BatchSize:     120,            // 超过 100 行，验证按 <=100 行拆批写库
		FlushInterval: 10 * time.Second, // 极长定时器，确保由条数阈值立即触发而非定时器
		BatchWriter: func(wctx context.Context, rows []storage.CallLogRow) error {
			chunkSizesMu.Lock()
			chunkSizes = append(chunkSizes, len(rows))
			chunkSizesMu.Unlock()
			return store.WithTx(wctx, func(tx *gorm.DB) error {
				return tx.Clauses(clause.OnConflict{
					Columns:   []clause.Column{{Name: "log_id_hash"}},
					DoNothing: true,
				}).Create(&rows).Error
			})
		},
	})
	if err != nil {
		t.Fatalf("NewSQLLogsDomain failed: %v", err)
	}
	defer func() { _ = domain.Close(context.Background()) }()

	for i := 0; i < 120; i++ {
		if err := domain.AppendCall(ctx, map[string]any{
			"id":      fmt.Sprintf("batch-%03d", i),
			"summary": "batch test",
			"detail": map[string]any{
				"endpoint": "/v1/images/generations",
				"status":   "success",
				"model":    "gpt-image-2.6",
			},
		}); err != nil {
			t.Fatalf("AppendCall(%d) failed: %v", i, err)
		}
	}

	waitUntil(t, 2*time.Second, "120 rows batch-size flush", func() bool {
		return domain.Stats().Flushed == 120
	})

	chunkSizesMu.Lock()
	gotChunks := append([]int(nil), chunkSizes...)
	chunkSizesMu.Unlock()

	if len(gotChunks) != 2 || gotChunks[0] != 100 || gotChunks[1] != 20 {
		t.Fatalf("expected chunks [100, 20], got %v", gotChunks)
	}
	var dbCount int64
	if err := store.DB().Model(&storage.CallLogRow{}).Count(&dbCount).Error; err != nil {
		t.Fatal(err)
	}
	if dbCount != 120 {
		t.Fatalf("db count = %d, want 120", dbCount)
	}
}

func TestSQLLogsTimerFlushAndIndependentContext(t *testing.T) {
	t.Parallel()
	store := newTestSQLLogsStore(t)

	domain, err := NewSQLLogsDomain(context.Background(), store, SQLLogsConfig{
		QueueCapacity: 64,
		BatchSize:     32, // 远大于写入条数，确保由 FlushInterval 触发刷盘
		FlushInterval: 35 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = domain.Close(context.Background()) }()

	// 模拟 HTTP 请求已取消的场景：AppendCall 必须仍可入队，后台使用独立超时上下文落库。
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	for i := 0; i < 3; i++ {
		if err := domain.AppendCall(canceledCtx, map[string]any{
			"id":      fmt.Sprintf("timer-%d", i),
			"summary": "timer flush call",
			"detail": map[string]any{
				"endpoint": "/v1/images/generations",
				"status":   "failed",
				"model":    "vivify-pro",
			},
		}); err != nil {
			t.Fatalf("AppendCall with canceled ctx failed: %v", err)
		}
	}

	waitUntil(t, 2*time.Second, "timer flush of 3 items", func() bool {
		return domain.Stats().Flushed == 3
	})

	page, err := domain.QueryLogs(context.Background(), LogQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || len(page.Items) != 3 {
		t.Fatalf("expected 3 flushed logs, got total=%d len=%d", page.Total, len(page.Items))
	}
}

func TestSQLLogsSlowWriterQueueFullNonBlockingAndRateLimitedAlert(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var clockMu sync.Mutex
	fakeNow := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		fakeNow = fakeNow.Add(d)
		clockMu.Unlock()
	}

	writerStarted := make(chan struct{}, 1)
	releaseWriter := make(chan struct{})

	var alertMu sync.Mutex
	var alerts []AsyncLogAlert

	domain, err := NewSQLLogsDomain(ctx, nil, SQLLogsConfig{
		QueueCapacity:    4,
		BatchSize:        2,
		FlushInterval:    10 * time.Millisecond,
		WriteTimeout:     2 * time.Second,
		MaxRetries:       -1,
		BaseRetryBackoff: -1,
		AlertInterval:    30 * time.Second,
		Clock:            getNow,
		OnAlert: func(a AsyncLogAlert) {
			// 验证独立告警汇绝不递归调用 AppendCall，仅收集告警记录。
			alertMu.Lock()
			alerts = append(alerts, a)
			alertMu.Unlock()
		},
		BatchWriter: func(wctx context.Context, rows []storage.CallLogRow) error {
			select {
			case writerStarted <- struct{}{}:
			default:
			}
			<-releaseWriter
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		select {
		case <-releaseWriter:
		default:
			close(releaseWriter)
		}
		_ = domain.Close(context.Background())
	}()

	// 先入队 2 条触发 worker 开始执行并阻塞在慢写入器上。
	for i := 0; i < 2; i++ {
		if err := domain.AppendCall(ctx, map[string]any{"id": fmt.Sprintf("inflight-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	<-writerStarted

	// 再连续快速写入 10 条（队列容量 4）：前 4 条入队，后 6 条非阻塞立即丢弃且不阻塞调用方。
	start := time.Now()
	for i := 0; i < 10; i++ {
		if err := domain.AppendCall(ctx, map[string]any{"id": fmt.Sprintf("burst-%d", i)}); err != nil {
			t.Fatalf("queue-full AppendCall must never fail business caller, got %v", err)
		}
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("AppendCall blocked caller for %v (must be non-blocking)", elapsed)
	}

	st := domain.Stats()
	if st.DroppedFull != 6 || st.QueueDepth != 4 || st.Enqueued != 6 {
		t.Fatalf("unexpected queue-full stats: %+v", st)
	}

	// 同一 30s 告警周期内 6 次连续丢弃仅触发 1 次限频告警。
	alertMu.Lock()
	if len(alerts) != 1 || alerts[0].Reason != "queue_full" || alerts[0].DroppedDelta != 1 {
		alertMu.Unlock()
		t.Fatalf("expected 1 rate-limited alert, got %+v", alerts)
	}
	alertMu.Unlock()

	// 推进时钟越过 AlertInterval（30s），再丢 1 条应触发第 2 次告警并携带累计丢弃增量（前 5 次被抑制 + 本次 1 次 = 6）。
	advanceClock(31 * time.Second)
	if err := domain.AppendCall(ctx, map[string]any{"id": "burst-after-window"}); err != nil {
		t.Fatal(err)
	}
	alertMu.Lock()
	if len(alerts) != 2 || alerts[1].DroppedDelta != 6 || alerts[1].DroppedFull != 7 {
		alertMu.Unlock()
		t.Fatalf("expected 2nd alert with accumulated delta=6 total=7, got %+v", alerts)
	}
	alertMu.Unlock()

	// 放行慢写入器并排空全部已入队 6 条。
	close(releaseWriter)
	if err := domain.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	final := domain.Stats()
	if final.Flushed != 6 || final.QueueDepth != 0 || final.DroppedFull != 7 {
		t.Fatalf("unexpected final stats: %+v", final)
	}
}

func TestSQLLogsRetryWithIdempotentDedupSameLogID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	var attempts atomic.Int32
	domain, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		QueueCapacity:    64,
		BatchSize:        2,
		FlushInterval:    20 * time.Millisecond,
		WriteTimeout:     2 * time.Second,
		MaxRetries:       3,
		BaseRetryBackoff: 5 * time.Millisecond,
		BatchWriter: func(wctx context.Context, rows []storage.CallLogRow) error {
			n := attempts.Add(1)
			// 第 1 次真实写入数据库后模拟网络超时返回 DeadlineExceeded（提交结果不明），
			// 第 2 次重试同批相同 log_id，验证 OnConflict DoNothing 零重复且成功确认。
			err := store.WithTx(wctx, func(tx *gorm.DB) error {
				return tx.Clauses(clause.OnConflict{
					Columns:   []clause.Column{{Name: "log_id_hash"}},
					DoNothing: true,
				}).Create(&rows).Error
			})
			if err != nil {
				return err
			}
			if n == 1 {
				return context.DeadlineExceeded
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = domain.Close(context.Background()) }()

	for _, id := range []string{"idem-log-1", "idem-log-2"} {
		if err := domain.AppendCall(ctx, map[string]any{
			"id":      id,
			"summary": "retry dedup test",
			"detail":  map[string]any{"status": "success", "model": "gpt-image-2.6"},
		}); err != nil {
			t.Fatal(err)
		}
	}

	if err := domain.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	st := domain.Stats()
	if st.Retries != 1 || st.Flushed != 2 || st.DroppedWriteFailed != 0 || st.UncertainCommits != 0 {
		t.Fatalf("unexpected retry-success stats: %+v", st)
	}
	var count int64
	if err := store.DB().Model(&storage.CallLogRow{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("idempotent retry produced duplicate rows: count=%d, want 2", count)
	}
}

func TestSQLLogsWriteFailureAndCommitUncertainAccounting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("non_timeout_failure_does_not_mark_uncertain", func(t *testing.T) {
		t.Parallel()
		var alerts []AsyncLogAlert
		var alertMu sync.Mutex

		domain, err := NewSQLLogsDomain(ctx, nil, SQLLogsConfig{
			QueueCapacity:    32,
			BatchSize:        3,
			FlushInterval:    15 * time.Millisecond,
			WriteTimeout:     500 * time.Millisecond,
			MaxRetries:       2,
			BaseRetryBackoff: 2 * time.Millisecond,
			AlertInterval:    -1,
			OnAlert: func(a AsyncLogAlert) {
				alertMu.Lock()
				alerts = append(alerts, a)
				alertMu.Unlock()
			},
			BatchWriter: func(context.Context, []storage.CallLogRow) error {
				return errors.New("connection refused")
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = domain.Close(context.Background()) }()

		for i := 0; i < 3; i++ {
			_ = domain.AppendCall(ctx, map[string]any{"id": fmt.Sprintf("fail-%d", i)})
		}
		if err := domain.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		st := domain.Stats()
		if st.Retries != 2 || st.DroppedWriteFailed != 3 || st.UncertainCommits != 0 || st.Flushed != 0 {
			t.Fatalf("unexpected non-timeout failure stats: %+v", st)
		}
		alertMu.Lock()
		if len(alerts) != 1 || alerts[0].Reason != "write_failed" || alerts[0].DroppedDelta != 3 {
			alertMu.Unlock()
			t.Fatalf("unexpected alerts: %+v", alerts)
		}
		alertMu.Unlock()
	})

	t.Run("timeout_exhaustion_marks_uncertain_commits", func(t *testing.T) {
		t.Parallel()
		var alerts []AsyncLogAlert
		var alertMu sync.Mutex

		domain, err := NewSQLLogsDomain(ctx, nil, SQLLogsConfig{
			QueueCapacity:    32,
			BatchSize:        4,
			FlushInterval:    15 * time.Millisecond,
			WriteTimeout:     30 * time.Millisecond,
			MaxRetries:       2,
			BaseRetryBackoff: 2 * time.Millisecond,
			AlertInterval:    -1,
			OnAlert: func(a AsyncLogAlert) {
				alertMu.Lock()
				alerts = append(alerts, a)
				alertMu.Unlock()
			},
			BatchWriter: func(wctx context.Context, _ []storage.CallLogRow) error {
				<-wctx.Done()
				return wctx.Err()
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = domain.Close(context.Background()) }()

		for i := 0; i < 4; i++ {
			_ = domain.AppendCall(ctx, map[string]any{"id": fmt.Sprintf("timeout-%d", i)})
		}
		if err := domain.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		st := domain.Stats()
		if st.Retries != 2 || st.DroppedWriteFailed != 4 || st.UncertainCommits != 4 || st.Flushed != 0 {
			t.Fatalf("unexpected timeout failure stats: %+v", st)
		}
		alertMu.Lock()
		if len(alerts) != 1 || alerts[0].Reason != "commit_uncertain" || alerts[0].UncertainCommits != 4 {
			alertMu.Unlock()
			t.Fatalf("unexpected commit_uncertain alerts: %+v", alerts)
		}
		alertMu.Unlock()
	})
}

func TestSQLLogsSanitizationAndOversizedDetailCap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	const maxBytes = 1024
	domain, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		QueueCapacity:  32,
		BatchSize:      1,
		FlushInterval:  20 * time.Millisecond,
		MaxRecordBytes: maxBytes,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = domain.Close(context.Background()) }()

	rawAPIKey := "sk-live-secret-key-9876543210abcdef"
	rawPassword := "SuperSecretPass!2026"
	rawProxyUser := "puser:ppass999"
	rawImg := bytes.Repeat([]byte{0x89, 0x50, 0x4e, 0x47}, 32)
	rawB64 := base64.StdEncoding.EncodeToString(rawImg)

	if err := domain.AppendCall(ctx, map[string]any{
		"id":      "sanitize-cap-1",
		"summary": "Authorization: Bearer " + rawAPIKey + " via http://" + rawProxyUser + "@127.0.0.1:8080",
		"detail": map[string]any{
			"endpoint":     "/v1/images/generations",
			"status":       "failed",
			"error_code":   "upstream_error",
			"api_key_id":   "key-safe-1",
			"account_id":   "token:abcdef1234",
			"api_key":      rawAPIKey,
			"password":     rawPassword,
			"b64_json":     rawB64,
			"raw_bytes":    rawImg,
			"huge_message": strings.Repeat("error detail payload ", 400),
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := domain.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	var row storage.CallLogRow
	if err := store.DB().Where("log_id_hash = ?", storage.HashKeySHA256("sanitize-cap-1")).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if len(row.DetailJSON) > maxBytes {
		t.Fatalf("detail_json length = %d, exceeds MaxRecordBytes=%d", len(row.DetailJSON), maxBytes)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(row.DetailJSON), &parsed); err != nil {
		t.Fatalf("capped detail_json must be valid JSON: %v (%s)", err, row.DetailJSON)
	}
	if parsed["_truncated"] != true {
		t.Fatalf("expected _truncated=true on oversized detail, got %+v", parsed)
	}
	if parsed["api_key_id"] != "key-safe-1" || parsed["account_id"] != "token:abcdef1234" {
		t.Fatalf("safe metadata lost: %+v", parsed)
	}

	combined := row.Summary + " " + string(row.DetailJSON)
	testkit.AssertNoSecrets(t, "jm_call_logs persisted row", combined,
		rawAPIKey, rawPassword, rawProxyUser, "ppass999", rawB64,
	)
}

func TestSQLLogsPauseAndDrainRestoreBoundaryAndTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("pause_and_drain_timeout_aborts_cleanly_then_resumes", func(t *testing.T) {
		t.Parallel()
		started := make(chan struct{}, 1)
		release := make(chan struct{})

		domain, err := NewSQLLogsDomain(ctx, nil, SQLLogsConfig{
			QueueCapacity: 16,
			BatchSize:     1,
			FlushInterval: 10 * time.Millisecond,
			WriteTimeout:  2 * time.Second,
			BatchWriter: func(wctx context.Context, rows []storage.CallLogRow) error {
				select {
				case started <- struct{}{}:
				default:
				}
				<-release
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			select {
			case <-release:
			default:
				close(release)
			}
			_ = domain.Close(context.Background())
		}()

		_ = domain.AppendCall(ctx, map[string]any{"id": "slow-1"})
		<-started

		shortCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
		defer cancel()
		if err := domain.PauseAndDrain(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded on blocked PauseAndDrain, got %v", err)
		}

		// 放行旧写者后 Resume 恢复正常运行。
		close(release)
		domain.Resume()
		_ = domain.AppendCall(ctx, map[string]any{"id": "after-abort"})
		if err := domain.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		if domain.Stats().Flushed != 2 {
			t.Fatalf("expected 2 flushed after resume, got %+v", domain.Stats())
		}
	})

	t.Run("no_old_batch_bleeds_across_restore_boundary", func(t *testing.T) {
		t.Parallel()
		store := newTestSQLLogsStore(t)
		domain, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
			QueueCapacity: 64,
			BatchSize:     32,
			FlushInterval: 10 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = domain.Close(context.Background()) }()

		// 恢复前入队 5 条（尚未到定时器也未满批）。
		for i := 0; i < 5; i++ {
			_ = domain.AppendCall(ctx, map[string]any{"id": fmt.Sprintf("pre-restore-%d", i)})
		}

		// PauseAndDrain 必须彻底排空并停掉旧工作协程。
		drainCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := domain.PauseAndDrain(drainCtx); err != nil {
			t.Fatalf("PauseAndDrain failed: %v", err)
		}
		if domain.Stats().Flushed != 5 || domain.Stats().QueueDepth != 0 {
			t.Fatalf("pre-restore batch not drained: %+v", domain.Stats())
		}

		// 模拟 Q4 原地覆盖恢复：清空 jm_call_logs 并写入恢复快照中的 generation=77。
		if err := store.WithTx(ctx, func(tx *gorm.DB) error {
			if err := tx.Where("1 = 1").Delete(&storage.CallLogRow{}).Error; err != nil {
				return err
			}
			return tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "domain"}},
				DoUpdates: clause.AssignmentColumns([]string{"generation", "updated_at_ms"}),
			}).Create(&storage.DomainMetaRow{
				Domain:      storage.DomainLogs,
				Generation:  77,
				UpdatedAtMs: time.Now().UTC().UnixMilli(),
			}).Error
		}); err != nil {
			t.Fatal(err)
		}

		// 维护暂停期间任何 AppendCall 都不得入队或写入恢复后的库。
		if err := domain.AppendCall(ctx, map[string]any{"id": "during-maintenance"}); err != nil {
			t.Fatal(err)
		}
		if domain.Stats().DroppedFull != 1 {
			t.Fatalf("expected DroppedFull=1 during pause, got %+v", domain.Stats())
		}

		// 恢复完成后 Resume：同步新 generation=77 并仅落盘恢复后的新日志。
		domain.Resume()
		if domain.Generation() != 77 {
			t.Fatalf("generation after Resume = %d, want 77", domain.Generation())
		}
		_ = domain.AppendCall(ctx, map[string]any{"id": "post-restore-1"})
		if err := domain.Flush(ctx); err != nil {
			t.Fatal(err)
		}

		page, err := domain.QueryLogs(ctx, LogQuery{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if page.Total != 1 || page.Items[0]["id"] != "post-restore-1" {
			t.Fatalf("old batch bled across restore boundary: %+v", page.Items)
		}
	})
}

func TestSQLLogsGracefulCloseDrainsRemainingAndIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	domain, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		QueueCapacity: 64,
		BatchSize:     64,
		FlushInterval: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 7; i++ {
		_ = domain.AppendCall(ctx, map[string]any{
			"id":      fmt.Sprintf("close-drain-%d", i),
			"summary": "shutdown drain",
		})
	}

	closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := domain.Close(closeCtx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	// 幂等二次 Close 与 Close 后 Resume 均安全无副作用。
	if err := domain.Close(closeCtx); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
	domain.Resume()

	if st := domain.Stats(); st.Flushed != 7 || st.QueueDepth != 0 {
		t.Fatalf("Close did not drain remaining items: %+v", st)
	}

	// Close 后追加丢弃且不 panic。
	if err := domain.AppendCall(ctx, map[string]any{"id": "after-close"}); err != nil {
		t.Fatal(err)
	}
	if domain.Stats().DroppedFull != 1 {
		t.Fatalf("expected DroppedFull=1 after Close, got %+v", domain.Stats())
	}

	var count int64
	if err := store.DB().Model(&storage.CallLogRow{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 7 {
		t.Fatalf("persisted count after Close = %d, want 7", count)
	}
}

func TestSQLLogsDeleteCASIdempotencyAndConcurrency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	domain, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		QueueCapacity: 256,
		BatchSize:     16,
		FlushInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = domain.Close(context.Background()) }()

	// 1. 先入队但未手动 Flush，验证 Delete 会先安全排空队列再删除目标 ID（不产生先删后刷竞态）。
	for _, id := range []string{"del-1", "del-2", "keep-1"} {
		_ = domain.AppendCall(ctx, map[string]any{"id": id, "summary": "delete test"})
	}

	res, err := domain.Delete(ctx, []string{"del-1", "del-2", "non-existent"}, WriteMeta{
		ExpectedGeneration: u64p(0),
		IdempotencyKey:     "del-idem-1",
	}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if res.Removed != 2 || res.Generation != 1 || res.PreviousGeneration != 0 || res.Idempotent {
		t.Fatalf("unexpected Delete result: %+v", res)
	}

	// 2. 幂等重放与冲突。
	replay, err := domain.Delete(ctx, []string{"del-2", "del-1", "non-existent"}, WriteMeta{
		IdempotencyKey: "del-idem-1",
	}, Actor{ID: "admin"})
	if err != nil || !replay.Idempotent || replay.Removed != 2 || replay.Generation != 1 {
		t.Fatalf("unexpected replay: %+v err=%v", replay, err)
	}
	_, err = domain.Delete(ctx, []string{"keep-1"}, WriteMeta{IdempotencyKey: "del-idem-1"}, Actor{ID: "admin"})
	var idemErr *LogsIdempotencyConflictError
	if !errors.As(err, &idemErr) {
		t.Fatalf("expected LogsIdempotencyConflictError, got %T: %v", err, err)
	}

	// 3. expected_generation 冲突。
	_, err = domain.Delete(ctx, []string{"keep-1"}, WriteMeta{ExpectedGeneration: u64p(0)}, Actor{ID: "admin"})
	var genErr *LogsGenerationConflictError
	if !errors.As(err, &genErr) || genErr.Current != 1 {
		t.Fatalf("expected LogsGenerationConflictError(current=1), got %T: %v", err, err)
	}

	// 4. 无匹配行的 no-op 删除不推进 generation。
	noop, err := domain.Delete(ctx, []string{"missing-id"}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil || noop.Removed != 0 || noop.Generation != 1 || domain.Generation() != 1 {
		t.Fatalf("noop delete = %+v err=%v", noop, err)
	}

	// 5. 并发 AppendCall 与 Delete 无竞态。
	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 6; i++ {
				id := fmt.Sprintf("conc-w%d-i%d", worker, i)
				_ = domain.AppendCall(ctx, map[string]any{"id": id, "summary": "conc"})
				if i%2 == 0 {
					if _, delErr := domain.Delete(ctx, []string{id}, WriteMeta{}, Actor{ID: "admin"}); delErr != nil {
						errCh <- delErr
						return
					}
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent Delete error: %v", err)
	}
	if err := domain.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	// 初始保留 keep-1（1 条）+ 4 worker × 3 未删奇数条 = 13 条。
	page, err := domain.QueryLogs(ctx, LogQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 13 {
		t.Fatalf("remaining concurrent logs = %d, want 13", page.Total)
	}
}

func TestSQLLogsQueryLogsFiltersPaginationFacetsStatsAndDBError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	domain, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		QueueCapacity: 64,
		BatchSize:     16,
		FlushInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = domain.Close(context.Background()) }()

	records := []map[string]any{
		{
			"id":      "q-1",
			"time":    "2026-12-25 09:00:00",
			"type":    "call",
			"summary": "POST /v1/images/generations [gpt-image-2.6] success",
			"detail": map[string]any{
				"endpoint":        "/v1/images/generations",
				"status":          "success",
				"http_status":     200,
				"model":           "gpt-image-2.6",
				"account_id":      "token:1111111111",
				"conversation_id": "conv-a",
				"trace_id":        "tr-1",
			},
		},
		{
			"id":      "q-2",
			"time":    "2026-12-26 12:00:00",
			"type":    "call",
			"summary": "POST /v1/images/edits [gpt-image-2.6] limited 100%_rate",
			"detail": map[string]any{
				"endpoint":        "/v1/images/edits",
				"status":          "limited",
				"http_status":     429,
				"error_code":      "rate_limit_exceeded",
				"model":           "gpt-image-2.6",
				"account_id":      "token:2222222222",
				"conversation_id": "conv-b",
				"trace_id":        "tr-2",
			},
		},
		{
			"id":      "q-3",
			"time":    "2026-12-27 15:00:00",
			"type":    "call",
			"summary": "POST /api/diagnostics/images [vivify-pro] failed",
			"detail": map[string]any{
				"endpoint":        "/api/diagnostics/images",
				"status":          "failed",
				"http_status":     502,
				"error_code":      "upstream_error",
				"model":           "vivify-pro",
				"account_id":      "token:1111111111",
				"conversation_id": "conv-a",
				"trace_id":        "tr-3",
			},
		},
		{
			"id":      "q-4",
			"time":    "2026-12-27 16:00:00",
			"type":    "system",
			"summary": "system maintenance event",
			"detail": map[string]any{
				"endpoint": "/api/backup",
				"status":   "success",
				"model":    "",
			},
		},
	}
	for _, r := range records {
		if err := domain.AppendCall(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := domain.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. 全量分页：最新在前（q-4 -> q-3 -> q-2 -> q-1），limit=2 offset=0 -> HasMore=true；
	//    同时验证 facets 与 stats 统计的是整个筛选窗口（4 条），而非单页 2 条。
	page1, err := domain.QueryLogs(ctx, LogQuery{Limit: 2, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if page1.Total != 4 || !page1.HasMore || len(page1.Items) != 2 {
		t.Fatalf("page1 meta = total:%d hasMore:%v len:%d", page1.Total, page1.HasMore, len(page1.Items))
	}
	if page1.Items[0]["id"] != "q-4" || page1.Items[1]["id"] != "q-3" {
		t.Fatalf("page1 order mismatch: %+v", page1.Items)
	}
	if page1.Stats["total"] != 4 || page1.Stats["success"] != 2 || page1.Stats["failed"] != 1 || page1.Stats["limited"] != 1 || page1.Stats["image"] != 2 {
		t.Fatalf("page1 stats mismatch: %+v", page1.Stats)
	}
	if page1.Facets["models"]["gpt-image-2.6"] != 2 || page1.Facets["models"]["vivify-pro"] != 1 {
		t.Fatalf("page1 model facets mismatch: %+v", page1.Facets["models"])
	}
	if page1.Facets["accounts"]["token:1111111111"] != 2 || page1.Facets["accounts"]["token:2222222222"] != 1 {
		t.Fatalf("page1 account facets mismatch: %+v", page1.Facets["accounts"])
	}

	// 2. 组合筛选：type + date range + account + conversation_id。
	filtered, err := domain.QueryLogs(ctx, LogQuery{
		Type:           "call",
		StartDate:      "2026-12-26",
		EndDate:        "2026-12-27",
		Account:        "token:1111111111",
		ConversationID: "conv-a",
		Limit:          10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if filtered.Total != 1 || len(filtered.Items) != 1 || filtered.Items[0]["id"] != "q-3" {
		t.Fatalf("filtered mismatch: %+v", filtered)
	}

	// 3. 含 SQL LIKE 通配符的 search（"100%_rate"）必须精准字面量匹配 q-2，不把 % / _ 当通配符误匹配其它行。
	searched, err := domain.QueryLogs(ctx, LogQuery{Search: "100%_rate", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if searched.Total != 1 || searched.Items[0]["id"] != "q-2" {
		t.Fatalf("search wildcard escape mismatch: %+v", searched)
	}

	// 4. 数据库关闭后 QueryLogs 必须返回真实错误，绝不静默返回空结果。
	_ = domain.Close(ctx)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.QueryLogs(ctx, LogQuery{Limit: 10}); err == nil {
		t.Fatal("expected real DB error on QueryLogs after Close, got nil")
	}
}

// TestSQLLogsLongIDTruncationMatchesHashAndDeletes 回归验证 N1：
// 超过 128 runes 的 log_id（含 ASCII 与多字节 UTF-8）在入库前先截断再计算 log_id_hash，
// 确保 QueryLogs 返回的 id 与数据库 log_id_hash 一致，Delete 按返回 id 可精确删除。
func TestSQLLogsLongIDTruncationMatchesHashAndDeletes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	domain, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		QueueCapacity: 32,
		BatchSize:     8,
		FlushInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = domain.Close(context.Background()) }()

	longASCII := "call:long:ascii:" + strings.Repeat("seg:01:", 25)
	longUTF8 := "日志超长标识:" + strings.Repeat("中", 145)
	for _, id := range []string{longASCII, longUTF8} {
		if err := domain.AppendCall(ctx, map[string]any{
			"id":      id,
			"summary": "oversized id deletion regression",
			"detail":  map[string]any{"status": "success", "endpoint": "/v1/images/generations"},
		}); err != nil {
			t.Fatalf("AppendCall failed: %v", err)
		}
	}
	if err := domain.Flush(ctx); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}

	var dbRows []storage.CallLogRow
	if err := store.DB().Order("seq_id ASC").Find(&dbRows).Error; err != nil {
		t.Fatal(err)
	}
	if len(dbRows) != 2 {
		t.Fatalf("persisted rows = %d, want 2", len(dbRows))
	}
	for _, row := range dbRows {
		if gotRunes := utf8.RuneCountInString(row.LogID); gotRunes != 128 {
			t.Fatalf("stored LogID rune len = %d, want 128 (%q)", gotRunes, row.LogID)
		}
		if wantHash := storage.HashKeySHA256(row.LogID); row.LogIDHash != wantHash {
			t.Fatalf("LogIDHash mismatch: got %s, want HashKeySHA256(truncated LogID) %s", row.LogIDHash, wantHash)
		}
	}

	page, err := domain.QueryLogs(ctx, LogQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("QueryLogs = total:%d len:%d, want 2", page.Total, len(page.Items))
	}
	returnedIDs := []string{
		fmt.Sprint(page.Items[0]["id"]),
		fmt.Sprint(page.Items[1]["id"]),
	}

	delRes, err := domain.Delete(ctx, returnedIDs, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Delete by returned truncated IDs failed: %v", err)
	}
	if delRes.Removed != 2 {
		t.Fatalf("Delete removed = %d, want 2", delRes.Removed)
	}
	after, err := domain.QueryLogs(ctx, LogQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if after.Total != 0 {
		t.Fatalf("remaining logs after Delete = %d, want 0", after.Total)
	}
}

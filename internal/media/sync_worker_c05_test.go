package media

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func TestC05_ListSyncJobs_PaginationLikeEscapeSanitizeAndBatches(t *testing.T) {
	ctx := context.Background()
	store := openTestMediaSQLStore(t)

	const secretPass = "C05DavSecretPass!9876"
	const secretUser = "c05_dav_admin"
	imgCfg := config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeBoth,
		DefaultNodeID: "node_a",
		Nodes: []config.WebDAVNodeConfig{
			{
				ID:       "node_a",
				Name:     "主节点 A",
				URL:      "https://dav-a.internal.example/webdav",
				RootPath: "jovemage/a",
				Username: secretUser,
				Password: secretPass,
				Enabled:  true,
			},
			{
				ID:       "node_b",
				Name:     "停用节点 B",
				URL:      "https://dav-b.internal.example/webdav",
				RootPath: "jovemage/b",
				Username: "user_b",
				Password: "pass_b_secret",
				Enabled:  false,
			},
		},
	}

	worker, err := NewMediaSyncWorker(MediaSyncWorkerConfig{
		SQLStore:      store,
		StorageConfig: func() config.ImageStorageConfig { return imgCfg },
		Now:           func() time.Time { return time.Unix(1750000000, 0) },
	})
	if err != nil {
		t.Fatalf("NewMediaSyncWorker: %v", err)
	}

	// 1. 空表查询返回非 nil 空切片与零汇总。
	emptyPage, err := worker.ListSyncJobs(ctx, SyncJobsFilter{})
	if err != nil {
		t.Fatalf("ListSyncJobs(empty): %v", err)
	}
	if emptyPage.Items == nil || len(emptyPage.Items) != 0 || emptyPage.Batches == nil || len(emptyPage.Batches) != 0 {
		t.Fatalf("empty page must return non-nil empty slices: %+v", emptyPage)
	}
	if emptyPage.Total != 0 || emptyPage.HasMore || emptyPage.Page != 1 || emptyPage.PageSize != DefaultSyncJobsPageSize {
		t.Fatalf("unexpected empty page meta: %+v", emptyPage)
	}

	// 2. 写入 75 条 failed（含脏错误脱敏样本与 LIKE 通配符样本）、10 条 paused_node_disabled、
	//    2 条 succeeded、1 条 pending、1 条 running、1 条 cleanup_staging，并构造 22 个非空批次。
	baseTS := int64(1750000000)
	rows := make([]storage.MediaSyncJobRow, 0, 120)
	for i := 1; i <= 75; i++ {
		rel := fmt.Sprintf("2026-06-15/fail_%03d.png", i)
		batchID := "batch_main_1"
		nodeID := "node_a"
		sourceKind := storage.MediaSyncSourceLocal
		lastErr := fmt.Sprintf("remote put timeout #%d", i)
		if i > 50 {
			batchID = "batch_main_2"
			sourceKind = storage.MediaSyncSourceStaging
		}
		if i == 74 {
			// 注入未脱敏 URL、用户名、密码与 IP，验证读侧二次脱敏彻底抹除。
			lastErr = fmt.Sprintf("PUT https://%s:%s@10.20.30.40:8443/webdav/%s failed with password=%s", secretUser, secretPass, rel, secretPass)
		}
		if i == 75 {
			// 含 LIKE 特殊字符 % / _ / !，验证参数化转义不会误匹配其他行。
			lastErr = "status 100%_special!token failure"
			batchID = "" // 非批次自动补传，不应进入 batches 列表
		}
		rows = append(rows, storage.MediaSyncJobRow{
			JobID:       fmt.Sprintf("job_fail_%03d", i),
			RelHash:     storage.HashKeySHA256(rel),
			Rel:         rel,
			NodeID:      nodeID,
			SourceKind:  sourceKind,
			BatchID:     batchID,
			Status:      storage.MediaSyncStatusFailed,
			Attempts:    3,
			MaxAttempts: 8,
			LastError:   lastErr,
			CreatedAtS:  baseTS + int64(i),
			UpdatedAtS:  baseTS + int64(i),
		})
	}
	for i := 1; i <= 10; i++ {
		rel := fmt.Sprintf("2026-06-15/paused_%02d.png", i)
		batchID := "batch_main_1"
		if i > 4 {
			batchID = "batch_paused_b"
		}
		rows = append(rows, storage.MediaSyncJobRow{
			JobID:       fmt.Sprintf("job_paused_%02d", i),
			RelHash:     storage.HashKeySHA256(rel),
			Rel:         rel,
			NodeID:      "node_b",
			SourceKind:  storage.MediaSyncSourceLocal,
			BatchID:     batchID,
			Status:      storage.MediaSyncStatusPausedNodeDisabled,
			Attempts:    1,
			MaxAttempts: 8,
			LastError:   "node disabled",
			CreatedAtS:  baseTS + 100 + int64(i),
			UpdatedAtS:  baseTS + 100 + int64(i),
		})
	}
	extraStates := []struct {
		id         string
		rel        string
		batchID    string
		status     string
		sourceKind string
		ts         int64
	}{
		{"job_ok_1", "2026-06-15/ok_1.png", "batch_main_1", storage.MediaSyncStatusSucceeded, storage.MediaSyncSourceLocal, baseTS + 201},
		{"job_ok_2", "2026-06-15/ok_2.png", "batch_main_2", storage.MediaSyncStatusSucceeded, storage.MediaSyncSourceLocal, baseTS + 202},
		{"job_pend_1", "2026-06-15/pend_1.png", "batch_main_1", storage.MediaSyncStatusPending, storage.MediaSyncSourceLocal, baseTS + 203},
		{"job_run_1", "2026-06-15/run_1.png", "batch_main_1", storage.MediaSyncStatusRunning, storage.MediaSyncSourceStaging, baseTS + 204},
		{"job_clean_1", "2026-06-15/clean_1.png", "batch_main_2", storage.MediaSyncStatusCleanupStaging, storage.MediaSyncSourceStaging, baseTS + 205},
	}
	for _, es := range extraStates {
		rows = append(rows, storage.MediaSyncJobRow{
			JobID:       es.id,
			RelHash:     storage.HashKeySHA256(es.rel),
			Rel:         es.rel,
			NodeID:      "node_a",
			SourceKind:  es.sourceKind,
			BatchID:     es.batchID,
			Status:      es.status,
			Attempts:    1,
			MaxAttempts: 8,
			CreatedAtS:  es.ts,
			UpdatedAtS:  es.ts,
		})
	}
	// 再追加 19 个较老的历史批次（总计 3 + 19 = 22 个非空批次），验证 batches 仅保留最近 20 个。
	for i := 1; i <= 19; i++ {
		rel := fmt.Sprintf("2026-06-14/old_batch_%02d.png", i)
		rows = append(rows, storage.MediaSyncJobRow{
			JobID:       fmt.Sprintf("job_old_b_%02d", i),
			RelHash:     storage.HashKeySHA256(rel),
			Rel:         rel,
			NodeID:      "node_a",
			SourceKind:  storage.MediaSyncSourceLocal,
			BatchID:     fmt.Sprintf("batch_old_%02d", i),
			Status:      storage.MediaSyncStatusSucceeded,
			Attempts:    1,
			MaxAttempts: 8,
			CreatedAtS:  baseTS - 1000 + int64(i),
			UpdatedAtS:  baseTS - 1000 + int64(i),
		})
	}
	if err := store.DB().Create(&rows).Error; err != nil {
		t.Fatalf("seed sync jobs: %v", err)
	}

	// 3. 验证 75 条 failed 分两页完整拉取，且 summary 反映全量分布，last_error 二次脱敏。
	p1, err := worker.ListSyncJobs(ctx, SyncJobsFilter{
		Statuses: []string{storage.MediaSyncStatusFailed},
		Page:     1,
		PageSize: 50,
	})
	if err != nil {
		t.Fatalf("ListSyncJobs(failed p1): %v", err)
	}
	if p1.Total != 75 || len(p1.Items) != 50 || !p1.HasMore {
		t.Fatalf("p1 mismatch: total=%d len=%d hasMore=%v", p1.Total, len(p1.Items), p1.HasMore)
	}
	if p1.Summary.Failed != 75 || p1.Summary.PausedNodeDisabled != 10 || p1.Summary.Succeeded != 21 ||
		p1.Summary.Pending != 1 || p1.Summary.Running != 1 || p1.Summary.CleanupStaging != 1 || p1.Summary.Total != 109 {
		t.Fatalf("unexpected full summary: %+v", p1.Summary)
	}
	// 验证第 74 条脏错误被彻底脱敏（含第 1 页顶部，因为 updated_at 最大）。
	foundDirty := false
	for _, it := range p1.Items {
		if it.JobID == "job_fail_074" {
			foundDirty = true
			if strings.Contains(it.LastError, secretPass) || strings.Contains(it.LastError, secretUser) ||
				strings.Contains(it.LastError, "10.20.30.40") || strings.Contains(it.LastError, "https://") {
				t.Fatalf("last_error leaked sensitive data: %q", it.LastError)
			}
		}
	}
	if !foundDirty {
		t.Fatalf("expected job_fail_074 on page 1")
	}

	p2, err := worker.ListSyncJobs(ctx, SyncJobsFilter{
		Statuses: []string{storage.MediaSyncStatusFailed},
		Page:     2,
		PageSize: 50,
	})
	if err != nil {
		t.Fatalf("ListSyncJobs(failed p2): %v", err)
	}
	if p2.Total != 75 || len(p2.Items) != 25 || p2.HasMore {
		t.Fatalf("p2 mismatch: total=%d len=%d hasMore=%v", p2.Total, len(p2.Items), p2.HasMore)
	}

	// 4. 验证 LIKE 转义精确命中 100%_special!token。
	qRes, err := worker.ListSyncJobs(ctx, SyncJobsFilter{Query: "100%_special!token"})
	if err != nil {
		t.Fatalf("ListSyncJobs(q escape): %v", err)
	}
	if qRes.Total != 1 || len(qRes.Items) != 1 || qRes.Items[0].JobID != "job_fail_075" {
		t.Fatalf("LIKE escape query mismatch: %+v", qRes)
	}

	// 5. 验证超大 page 不溢出且返回空列表。
	overPage, err := worker.ListSyncJobs(ctx, SyncJobsFilter{
		Page:     math.MaxInt,
		PageSize: MaxSyncJobsPageSize,
	})
	if err != nil {
		t.Fatalf("ListSyncJobs(max page): %v", err)
	}
	if len(overPage.Items) != 0 || overPage.HasMore || overPage.Total != 109 {
		t.Fatalf("overflow page mismatch: len=%d hasMore=%v total=%d", len(overPage.Items), overPage.HasMore, overPage.Total)
	}

	// 6. 验证 batches 限制 20 个、最新排前且 paused_node_disabled 绝不计入 succeeded 或 pending。
	if len(p1.Batches) != DefaultSyncBatchesLimit {
		t.Fatalf("batches len = %d, want %d", len(p1.Batches), DefaultSyncBatchesLimit)
	}
	batchByID := make(map[string]SyncJobBatchSummary, len(p1.Batches))
	for _, b := range p1.Batches {
		if b.BatchID == "" {
			t.Fatalf("empty batch_id must never appear in batches")
		}
		batchByID[b.BatchID] = b
	}
	// 最老的两个历史批次 batch_old_01 / batch_old_02 应被 20 条上限截出。
	if _, exists := batchByID["batch_old_01"]; exists {
		t.Fatalf("batch_old_01 should be truncated beyond top 20")
	}
	if _, exists := batchByID["batch_old_02"]; exists {
		t.Fatalf("batch_old_02 should be truncated beyond top 20")
	}
	b1, ok := batchByID["batch_main_1"]
	if !ok {
		t.Fatalf("missing batch_main_1 in batches: %+v", p1.Batches)
	}
	// batch_main_1: 50 failed + 4 paused_node_disabled + 1 succeeded + 1 pending + 1 running = 57
	if b1.Total != 57 || b1.Failed != 50 || b1.PausedNodeDisabled != 4 || b1.Succeeded != 1 || b1.Pending != 2 {
		t.Fatalf("batch_main_1 counts mismatch: %+v", b1)
	}
	bPaused, ok := batchByID["batch_paused_b"]
	if !ok {
		t.Fatalf("missing batch_paused_b in batches: %+v", p1.Batches)
	}
	// batch_paused_b: 6 paused_node_disabled -> succeeded=0, pending=0, paused=6
	if bPaused.Total != 6 || bPaused.Succeeded != 0 || bPaused.Pending != 0 || bPaused.Failed != 0 || bPaused.PausedNodeDisabled != 6 || bPaused.NodeID != "node_b" {
		t.Fatalf("batch_paused_b counts mismatch (paused must never count as succeeded): %+v", bPaused)
	}
}

func TestC05_ReviewFixes_RetryEmptyGuard_SanitizeDualEndpoints_BatchesFilterAndNormRel(t *testing.T) {
	ctx := context.Background()
	store := openTestMediaSQLStore(t)

	const (
		davUserA     = "rf_dav_user_a"
		davPassA     = "RfDavPassA!7788"
		davPassB     = "RfDavPassB!9900"
		proxyPassAt  = "px_p@ss@word!5566"
		oldDavHost   = "legacy-unconfigured-dav.corp.internal"
		cookieSecret = "sid_cookie_secret_4433"
		sessSecret   = "jm_sess_cookie_9988"
		basicCred    = "raw_u:raw_p!12345"
		bearerCred   = "bearer_tok:1!2345"
		digestCred   = "digest_tok:1!2345"
		tokenCred    = "token_val:1!2345"
		jwtSecret    = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1c2VyX2MwNSJ9.SigSecretC05XYZ"
		jmKeySecret  = "jm_live_c05_secret_key_7788"
		skKeySecret  = "sk-projC05SecretKey123456"
		rtSecret     = "rt_refresh_secret_111"
		sessPrefSec  = "sess_pref_secret_222"
		rtokSecret   = "rtok_pref_secret_333"
		kvAccessTok  = "acc_tok_value_444"
		kvDavPass    = "dav_kv_pass_555!"
		kvAPIKey     = "api_key_val_666"
	)

	imgCfg := config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeBoth,
		DefaultNodeID: "node_a",
		Nodes: []config.WebDAVNodeConfig{
			{
				ID:       "node_a",
				Name:     "节点 A",
				URL:      "https://dav-a.rf.internal/webdav",
				RootPath: "jovemage/a",
				Username: davUserA,
				Password: davPassA,
				Enabled:  true,
			},
			{
				ID:       "node_b",
				Name:     "节点 B",
				URL:      "https://dav-b.rf.internal/webdav",
				RootPath: "jovemage/b",
				Username: "rf_dav_user_b",
				Password: davPassB,
				Enabled:  false,
			},
		},
	}

	worker, err := NewMediaSyncWorker(MediaSyncWorkerConfig{
		SQLStore:      store,
		StorageConfig: func() config.ImageStorageConfig { return imgCfg },
		Now:           func() time.Time { return time.Unix(1751000000, 0) },
	})
	if err != nil {
		t.Fatalf("NewMediaSyncWorker: %v", err)
	}

	// 1. C-2 直接单元测试：含 @ 密码代理 URL、未配置旧节点 webdav/webdavs/dav/davs URL、
	//    Cookie/Set-Cookie/jovemage_session=、Basic/Bearer/Digest/Token 含 :/!、JWT/jm_live_/sk-/rt_/sess_/rtok_、带前缀 KV。
	compositeSecretErr := errors.New(
		fmt.Sprintf(
			"proxy socks5://px_u:%s@10.20.30.40:1080 failed targeting webdavs://%s:8443/dav/a.png webdav://%s/b dav://%s/c davs://%s/d; "+
				"Cookie: a=%s; jovemage_session=%s\n"+
				`Set-Cookie: "jovemage_session=%s; HttpOnly" `+
				"Authorization: Basic %s, Bearer %s, Digest %s, Token %s, "+
				"jwt=%s key=%s oai=%s ref=%s %s %s "+
				`access_token=%s webdav_password="%s" x-api-key:%s other_node=%s`,
			proxyPassAt, oldDavHost, oldDavHost, oldDavHost, oldDavHost,
			cookieSecret, sessSecret,
			sessSecret,
			basicCred, bearerCred, digestCred, tokenCred,
			jwtSecret, jmKeySecret, skKeySecret, rtSecret, sessPrefSec, rtokSecret,
			kvAccessTok, kvDavPass, kvAPIKey, davPassB,
		),
	)
	nodeA := RemoteNodeFromConfig(imgCfg.Nodes[0])
	sanitizedOnce := SanitizeRemoteError(compositeSecretErr, nodeA)
	// 再次经过节点 B（模拟多节点二次脱敏），确保幂等且不破坏 [REDACTED] / [REDACTED_URL]。
	sanitizedTwice := sanitizeRemoteErrorString(sanitizedOnce, RemoteNodeFromConfig(imgCfg.Nodes[1]))
	if strings.Contains(sanitizedTwice, "[REDACTED]]") || strings.Contains(sanitizedTwice, "[REDACTED_URL]]") {
		t.Fatalf("multi-pass sanitize corrupted placeholder: %q", sanitizedTwice)
	}
	allSecrets := []string{
		proxyPassAt, "px_u:", oldDavHost, "webdavs://", "webdav://", "dav://", "davs://",
		cookieSecret, sessSecret, basicCred, bearerCred, digestCred, tokenCred,
		jwtSecret, jmKeySecret, skKeySecret, rtSecret, sessPrefSec, rtokSecret,
		kvAccessTok, kvDavPass, kvAPIKey, davPassA, davPassB, "10.20.30.40",
	}
	for _, sec := range allSecrets {
		if strings.Contains(sanitizedTwice, sec) {
			t.Fatalf("SanitizeRemoteError leaked %q in %q", sec, sanitizedTwice)
		}
	}

	// 2. 造数覆盖 C-1、C-2 双接口、W-1 批次节点/跨 Top20 筛选、N-3 规范化路径、N-5 异常状态归一化。
	baseTS := int64(1751000000)
	dirtyErr1 := fmt.Sprintf("proxy socks5://px_u:%s@10.20.30.40:1080 webdavs://%s/dav/1.png Basic %s access_token=%s webdav_password=%s",
		proxyPassAt, oldDavHost, basicCred, kvAccessTok, kvDavPass)
	dirtyErr2 := fmt.Sprintf("Cookie: sid=%s; jovemage_session=%s\nSet-Cookie: \"s=%s\" jwt=%s %s %s %s %s %s %s",
		cookieSecret, sessSecret, cookieSecret, jwtSecret, jmKeySecret, skKeySecret, rtSecret, sessPrefSec, rtokSecret, davPassB)

	seed := []storage.MediaSyncJobRow{
		{
			JobID: "rf_job_dirty_1", RelHash: storage.HashKeySHA256("2026-06-15/rf_dirty_1.png"), Rel: "2026-06-15/rf_dirty_1.png",
			NodeID: "node_a", SourceKind: storage.MediaSyncSourceLocal, BatchID: "batch_shared",
			Status: storage.MediaSyncStatusFailed, Attempts: 2, MaxAttempts: 3, LastError: dirtyErr1,
			CreatedAtS: baseTS + 500, UpdatedAtS: baseTS + 500,
		},
		{
			JobID: "rf_job_dirty_2", RelHash: storage.HashKeySHA256("2026-06-15/rf_dirty_2.png"), Rel: "2026-06-15/rf_dirty_2.png",
			NodeID: "node_a", SourceKind: storage.MediaSyncSourceLocal, BatchID: "batch_shared",
			Status: storage.MediaSyncStatusFailed, Attempts: 2, MaxAttempts: 3, LastError: dirtyErr2,
			CreatedAtS: baseTS + 499, UpdatedAtS: baseTS + 499,
		},
		{
			JobID: "rf_job_shared_b", RelHash: storage.HashKeySHA256("2026-06-15/rf_shared_b.png"), Rel: "2026-06-15/rf_shared_b.png",
			NodeID: "node_b", SourceKind: storage.MediaSyncSourceLocal, BatchID: "batch_shared",
			Status: storage.MediaSyncStatusPausedNodeDisabled, Attempts: 1, MaxAttempts: 3, LastError: "node disabled",
			CreatedAtS: baseTS + 498, UpdatedAtS: baseTS + 498,
		},
		{
			JobID: "rf_job_only_b", RelHash: storage.HashKeySHA256("2026-06-15/rf_only_b.png"), Rel: "2026-06-15/rf_only_b.png",
			NodeID: "node_b", SourceKind: storage.MediaSyncSourceLocal, BatchID: "batch_only_b",
			Status: storage.MediaSyncStatusPausedNodeDisabled, Attempts: 1, MaxAttempts: 3, LastError: "node disabled",
			CreatedAtS: baseTS + 497, UpdatedAtS: baseTS + 497,
		},
		// N-5：模拟历史异常状态，验证 summary 与 toSyncJobItem 均一致归入 failed。
		{
			JobID: "rf_job_weird_status", RelHash: storage.HashKeySHA256("2026-06-15/rf_weird.png"), Rel: "2026-06-15/rf_weird.png",
			NodeID: "node_a", SourceKind: storage.MediaSyncSourceLocal, BatchID: "",
			Status: "legacy_unknown_state", Attempts: 1, MaxAttempts: 3, LastError: "weird",
			CreatedAtS: baseTS + 496, UpdatedAtS: baseTS + 496,
		},
	}
	// 追加 22 个较老历史批次，使 batch_hist_01 落在 Top 20 之外。
	for i := 1; i <= 22; i++ {
		rel := fmt.Sprintf("2026-06-10/rf_hist_%02d.png", i)
		seed = append(seed, storage.MediaSyncJobRow{
			JobID: fmt.Sprintf("rf_hist_%02d", i), RelHash: storage.HashKeySHA256(rel), Rel: rel,
			NodeID: "node_a", SourceKind: storage.MediaSyncSourceLocal, BatchID: fmt.Sprintf("batch_hist_%02d", i),
			Status: storage.MediaSyncStatusSucceeded, Attempts: 1, MaxAttempts: 3,
			CreatedAtS: baseTS - 1000 + int64(i), UpdatedAtS: baseTS - 1000 + int64(i),
		})
	}
	if err := store.DB().Create(&seed).Error; err != nil {
		t.Fatalf("seed review-fix sync jobs: %v", err)
	}

	// 3. C-2 双接口一致性：GetSyncStatus 与 ListSyncJobs 均彻底脱敏 dirtyErr1 / dirtyErr2。
	statusSummary, err := worker.GetSyncStatus(ctx, "")
	if err != nil {
		t.Fatalf("GetSyncStatus: %v", err)
	}
	listPage, err := worker.ListSyncJobs(ctx, SyncJobsFilter{NodeID: "node_a", PageSize: 50})
	if err != nil {
		t.Fatalf("ListSyncJobs(node_a): %v", err)
	}
	statusErrByID := make(map[string]string, len(statusSummary.FailedJobs))
	for _, fj := range statusSummary.FailedJobs {
		statusErrByID[fj.JobID] = fj.LastError
	}
	listErrByID := make(map[string]string, len(listPage.Items))
	for _, it := range listPage.Items {
		listErrByID[it.JobID] = it.LastError
	}
	for _, jid := range []string{"rf_job_dirty_1", "rf_job_dirty_2"} {
		stErr, ok1 := statusErrByID[jid]
		lsErr, ok2 := listErrByID[jid]
		if !ok1 || !ok2 {
			t.Fatalf("expected %s in both GetSyncStatus(%v) and ListSyncJobs(%v)", jid, ok1, ok2)
		}
		if stErr != lsErr {
			t.Fatalf("GetSyncStatus and ListSyncJobs sanitized output diverged for %s:\nstatus=%q\nlist  =%q", jid, stErr, lsErr)
		}
		for _, sec := range allSecrets {
			if strings.Contains(stErr, sec) {
				t.Fatalf("GetSyncStatus leaked %q for %s: %q", sec, jid, stErr)
			}
		}
	}

	// 4. N-5：summary 异常状态归入 failed，且 6 态计数之和恒等于 summary.Total；toSyncJobItem 同口径。
	if listPage.Summary.Failed != 3 { // 2 failed + 1 legacy_unknown_state
		t.Fatalf("N-5 summary.Failed = %d, want 3 (2 failed + 1 abnormal); summary=%+v", listPage.Summary.Failed, listPage.Summary)
	}
	bucketSum := listPage.Summary.Pending + listPage.Summary.Running + listPage.Summary.CleanupStaging +
		listPage.Summary.Succeeded + listPage.Summary.Failed + listPage.Summary.PausedNodeDisabled
	if bucketSum != listPage.Summary.Total {
		t.Fatalf("N-5 summary bucket sum %d != total %d: %+v", bucketSum, listPage.Summary.Total, listPage.Summary)
	}
	foundWeird := false
	for _, it := range listPage.Items {
		if it.JobID == "rf_job_weird_status" {
			foundWeird = true
			if it.Status != storage.MediaSyncStatusFailed {
				t.Fatalf("N-5 abnormal item status = %q, want failed", it.Status)
			}
		}
	}
	if !foundWeird {
		t.Fatalf("expected rf_job_weird_status in listPage.Items")
	}

	// 5. W-1：batches 严格尊重 node_id 与跨 Top 20 的 batch_id 筛选。
	for _, b := range listPage.Batches {
		if b.BatchID == "batch_only_b" {
			t.Fatalf("W-1 node_a filter leaked node_b-only batch: %+v", b)
		}
		if b.BatchID == "batch_shared" {
			// node_a 下 batch_shared 仅有 2 条 failed，不含 node_b 的 1 条 paused_node_disabled。
			if b.NodeID != "node_a" || b.Total != 2 || b.Failed != 2 || b.PausedNodeDisabled != 0 {
				t.Fatalf("W-1 batch_shared under node_a contaminated by node_b: %+v", b)
			}
		}
	}
	nodeBPage, err := worker.ListSyncJobs(ctx, SyncJobsFilter{NodeID: "node_b"})
	if err != nil {
		t.Fatalf("ListSyncJobs(node_b): %v", err)
	}
	if len(nodeBPage.Batches) != 2 {
		t.Fatalf("W-1 node_b batches len = %d, want 2: %+v", len(nodeBPage.Batches), nodeBPage.Batches)
	}
	for _, b := range nodeBPage.Batches {
		if b.NodeID != "node_b" || b.Total != 1 || b.PausedNodeDisabled != 1 || b.Failed != 0 {
			t.Fatalf("W-1 node_b batch summary mismatch: %+v", b)
		}
	}
	// 筛选落在 Top 20 之外的老批次 batch_hist_01，batches 中必须补查返回。
	oldBatchPage, err := worker.ListSyncJobs(ctx, SyncJobsFilter{BatchID: "batch_hist_01"})
	if err != nil {
		t.Fatalf("ListSyncJobs(batch_hist_01): %v", err)
	}
	foundOldBatch := false
	for _, b := range oldBatchPage.Batches {
		if b.BatchID == "batch_hist_01" {
			foundOldBatch = true
			if b.Total != 1 || b.Succeeded != 1 || b.NodeID != "node_a" {
				t.Fatalf("W-1 old batch_hist_01 counts mismatch: %+v", b)
			}
		}
	}
	if !foundOldBatch {
		t.Fatalf("W-1 batch_hist_01 missing from batches when explicitly filtered: %+v", oldBatchPage.Batches)
	}
	// node_b + batch_hist_01 无交集，不应把 node_a 的 batch_hist_01 补进 node_b 批次列表。
	mismatchCombo, err := worker.ListSyncJobs(ctx, SyncJobsFilter{NodeID: "node_b", BatchID: "batch_hist_01"})
	if err != nil {
		t.Fatalf("ListSyncJobs(node_b + batch_hist_01): %v", err)
	}
	for _, b := range mismatchCombo.Batches {
		if b.BatchID == "batch_hist_01" {
			t.Fatalf("W-1 non-matching node_b+batch_hist_01 must not include node_a batch: %+v", b)
		}
	}

	// 6. N-3：rel 筛选先 NormalizeRelativePath，非法路径（含绝对路径/穿越/空段）短路空页，合法未归一化路径（如反斜杠）准确命中。
	for _, badRel := range []string{"../escape.png", "/2026-06-15/rf_dirty_1.png", "2026-06-15//rf_dirty_1.png", "C:/secret.png"} {
		badPage, err := worker.ListSyncJobs(ctx, SyncJobsFilter{Rel: badRel, Page: 2, PageSize: 25})
		if err != nil {
			t.Fatalf("ListSyncJobs(badRel=%q): %v", badRel, err)
		}
		if badPage.Total != 0 || len(badPage.Items) != 0 || badPage.Items == nil || badPage.Batches == nil || len(badPage.Batches) != 0 || badPage.HasMore || badPage.Page != 2 || badPage.PageSize != 25 {
			t.Fatalf("N-3 bad rel %q should short-circuit empty page, got %+v", badRel, badPage)
		}
	}
	for _, nonCanonRel := range []string{`2026-06-15\rf_dirty_1.png`, " 2026-06-15/rf_dirty_1.png "} {
		hitPage, err := worker.ListSyncJobs(ctx, SyncJobsFilter{Rel: nonCanonRel})
		if err != nil {
			t.Fatalf("ListSyncJobs(rel=%q): %v", nonCanonRel, err)
		}
		if hitPage.Total != 1 || len(hitPage.Items) != 1 || hitPage.Items[0].JobID != "rf_job_dirty_1" {
			t.Fatalf("N-3 non-canonical rel %q failed to normalize & match: %+v", nonCanonRel, hitPage)
		}
	}

	// 7. C-1：RetryFailedByRels(nil / []) 与 RetryFailedJobs([]) 严禁扩大为全量重试且返回错误，DB 零变更；
	//    显式全量仅允许通过 RetryFailedJobs(ctx, nil)。
	if n, err := worker.RetryFailedByRels(ctx, nil); err == nil || n != 0 {
		t.Fatalf("C-1 RetryFailedByRels(nil) = (%d, %v), want error & 0", n, err)
	}
	if n, err := worker.RetryFailedByRels(ctx, []string{}); err == nil || n != 0 {
		t.Fatalf("C-1 RetryFailedByRels([]) = (%d, %v), want error & 0", n, err)
	}
	if n, err := worker.RetryFailedJobs(ctx, []string{}); err == nil || n != 0 {
		t.Fatalf("C-1 RetryFailedJobs([]) = (%d, %v), want error & 0", n, err)
	}
	var failedBeforeAll int64
	if err := store.DB().Model(&storage.MediaSyncJobRow{}).Where("status = ?", storage.MediaSyncStatusFailed).Count(&failedBeforeAll).Error; err != nil {
		t.Fatalf("count failed before explicit full retry: %v", err)
	}
	if failedBeforeAll != 2 {
		t.Fatalf("C-1 rejected empty retries mutated DB: failed=%d, want 2", failedBeforeAll)
	}
	retriedAll, err := worker.RetryFailedJobs(ctx, nil)
	if err != nil || retriedAll != 2 {
		t.Fatalf("explicit RetryFailedJobs(ctx, nil) = (%d, %v), want (2, nil)", retriedAll, err)
	}
}

package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image/color"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/storage"
)

// TestSQLCatalogOwnershipPaginationAndGalleryListDelegation 验证：
//  1. 私图归属（api_key_id / owner_id）、任务溯源（task_id / image_index）与 SHA-256 完整持久化与读回；
//  2. ListPage 与 Gallery.List 在日期区间、媒体类型、大小写敏感标签、搜索（含通配符转义）及分页边界上与内存实现完全一致；
//  3. ListByTaskID 与 ListByReplicaStatus 走索引正确返回。
func TestSQLCatalogOwnershipPaginationAndGalleryListDelegation(t *testing.T) {
	store := openTestMediaSQLStore(t)
	catalog, err := NewSQLCatalog(store)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := NewSQLTagStore(store)
	if err != nil {
		t.Fatal(err)
	}

	memCat := NewMemoryCatalog()
	memTags := NewMemoryTagStore()

	w1, h1 := 512, 512
	seedItems := []MediaMetadata{
		{
			Rel:       "2026/12/20/cat_alpha.png",
			Size:      100,
			CreatedAt: "2026-12-20 08:00:00",
			Date:      "2026-12-20",
			Type:      TypeImage,
			Local:     true,
			Width:     &w1,
			Height:    &h1,
			ChannelID: "chatgpt",
			Model:     "gpt-image-2",
			TaskID:    "task-1",
			SHA256:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Extra: map[string]any{
				"api_key_id":  "key-owner-A",
				"image_index": 0,
				"custom_note": "keep-me",
			},
		},
		{
			Rel:       "2026/12/21/dog_100%_beta.png",
			Size:      250,
			CreatedAt: "2026-12-21 09:30:00",
			Date:      "2026-12-21",
			Type:      TypeImage,
			Local:     true,
			ChannelID: "vivify",
			Model:     "vivify-flux",
			TaskID:    "task-1",
			Extra: map[string]any{
				"owner_id":    "key-owner-B",
				"image_index": 1,
			},
		},
		{
			Rel:       "2026/12/22/clip.mp4",
			Size:      400,
			CreatedAt: "2026-12-22 10:00:00",
			Date:      "2026-12-22",
			Type:      TypeVideo,
			Local:     true,
			TaskID:    "task-2",
		},
		{
			Rel:       "2026/12/23/song.mp3",
			Size:      300,
			CreatedAt: "2026-12-23 11:00:00",
			Date:      "2026-12-23",
			Type:      TypeMusic,
			Local:     true,
			TaskID:    "task-3",
		},
		{
			Rel:       "2026/12/24/hero_gamma.png",
			Size:      500,
			CreatedAt: "2026-12-24 12:00:00",
			Date:      "2026-12-24",
			Type:      TypeImage,
			Local:     true,
			TaskID:    "task-4",
			Extra: map[string]any{
				"api_key_id": "key-owner-A",
			},
		},
	}

	for _, item := range seedItems {
		if err := catalog.Upsert(item); err != nil {
			t.Fatalf("SQLCatalog.Upsert(%s): %v", item.Rel, err)
		}
		if err := memCat.Upsert(item); err != nil {
			t.Fatalf("MemoryCatalog.Upsert(%s): %v", item.Rel, err)
		}
	}

	// 验证归属与自定义字段持久化
	gotA, ok := catalog.Get("2026/12/20/cat_alpha.png")
	if !ok {
		t.Fatal("missing cat_alpha.png")
	}
	if asString(gotA.Extra["api_key_id"]) != "key-owner-A" || gotA.TaskID != "task-1" || gotA.SHA256 != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("unexpected cat_alpha metadata: %+v extra=%+v", gotA, gotA.Extra)
	}
	if asString(gotA.Extra["custom_note"]) != "keep-me" || gotA.Width == nil || *gotA.Width != 512 {
		t.Fatalf("lost custom_note or dimensions: %+v", gotA)
	}

	gotB, ok := catalog.Get("2026/12/21/dog_100%_beta.png")
	if !ok || asString(gotB.Extra["owner_id"]) != "key-owner-B" {
		t.Fatalf("owner_id not preserved: ok=%v extra=%+v", ok, gotB.Extra)
	}
	// 验证 DB 列 owner_key_id 与索引字段准确落库
	var rowB storage.GalleryItemRow
	if err := store.DB().Where("rel_hash = ?", storage.HashKeySHA256("2026/12/21/dog_100%_beta.png")).First(&rowB).Error; err != nil {
		t.Fatal(err)
	}
	if rowB.OwnerKeyID != "key-owner-B" || rowB.TaskID != "task-1" || rowB.ImageIndex != 1 {
		t.Fatalf("unexpected GalleryItemRow columns: %+v", rowB)
	}

	// 验证 ListByTaskID 索引查询按 image_index 升序返回
	taskItems, err := catalog.ListByTaskID("task-1")
	if err != nil {
		t.Fatalf("ListByTaskID failed: %v", err)
	}
	if len(taskItems) != 2 || taskItems[0].Rel != "2026/12/20/cat_alpha.png" || taskItems[1].Rel != "2026/12/21/dog_100%_beta.png" {
		t.Fatalf("unexpected ListByTaskID order: %+v", taskItems)
	}

	// 设置大小写区分的标签（"Go" vs "go"）
	tagPairs := map[string][]string{
		"2026/12/20/cat_alpha.png":     {"Go", "portrait"},
		"2026/12/21/dog_100%_beta.png": {"go", "animal"},
		"2026/12/24/hero_gamma.png":    {"Go", "banner"},
	}
	for rel, list := range tagPairs {
		if _, err := tags.Set(rel, list); err != nil {
			t.Fatal(err)
		}
		if _, err := memTags.Set(rel, list); err != nil {
			t.Fatal(err)
		}
	}

	sqlGallery := Gallery{Catalog: catalog, Tags: tags}
	memGallery := Gallery{Catalog: memCat, Tags: memTags}
	fixedNow := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)

	queries := []struct {
		name string
		q    ListQuery
	}{
		{
			name: "all_paginated_page_1",
			q:    ListQuery{Limit: 2, Offset: 0, BaseURL: "https://img.example", RetentionDays: 7, Now: fixedNow},
		},
		{
			name: "all_paginated_page_2",
			q:    ListQuery{Limit: 2, Offset: 2, BaseURL: "https://img.example", RetentionDays: 7, Now: fixedNow},
		},
		{
			name: "offset_beyond_end_clamps_to_last_page",
			q:    ListQuery{Limit: 2, Offset: 99, Now: fixedNow},
		},
		{
			name: "date_range_and_media_type_image",
			q:    ListQuery{StartDate: "2026-12-20", EndDate: "2026-12-23", MediaType: TypeImage, Limit: 10, Now: fixedNow},
		},
		{
			name: "case_sensitive_tag_Go",
			q:    ListQuery{Tag: "Go", Limit: 10, Now: fixedNow},
		},
		{
			name: "case_sensitive_tag_go",
			q:    ListQuery{Tag: "go", Limit: 10, Now: fixedNow},
		},
		{
			name: "search_by_tag_keyword",
			q:    ListQuery{Search: "PORTRAIT", Limit: 10, Now: fixedNow},
		},
		{
			name: "search_escapes_sql_like_wildcard_percent",
			q:    ListQuery{Search: "100%", Limit: 10, Now: fixedNow},
		},
	}

	for _, tc := range queries {
		t.Run(tc.name, func(t *testing.T) {
			gotSQL := sqlGallery.List(tc.q)
			gotMem := memGallery.List(tc.q)

			if gotSQL.Total != gotMem.Total || gotSQL.TotalSize != gotMem.TotalSize || gotSQL.Counts != gotMem.Counts {
				t.Fatalf("summary mismatch:\nSQL: total=%d size=%d counts=%+v\nMEM: total=%d size=%d counts=%+v",
					gotSQL.Total, gotSQL.TotalSize, gotSQL.Counts, gotMem.Total, gotMem.TotalSize, gotMem.Counts)
			}
			if gotSQL.Page != gotMem.Page || gotSQL.PageSize != gotMem.PageSize || gotSQL.PageCount != gotMem.PageCount || gotSQL.Offset != gotMem.Offset || gotSQL.HasMore != gotMem.HasMore {
				t.Fatalf("pagination mismatch:\nSQL: %+v\nMEM: %+v", gotSQL, gotMem)
			}
			if len(gotSQL.Items) != len(gotMem.Items) {
				t.Fatalf("items len SQL=%d MEM=%d", len(gotSQL.Items), len(gotMem.Items))
			}
			for i := range gotSQL.Items {
				if gotSQL.Items[i].Rel != gotMem.Items[i].Rel || !reflect.DeepEqual(gotSQL.Items[i].Tags, gotMem.Items[i].Tags) {
					t.Fatalf("item[%d] mismatch:\nSQL: rel=%s tags=%v\nMEM: rel=%s tags=%v",
						i, gotSQL.Items[i].Rel, gotSQL.Items[i].Tags, gotMem.Items[i].Rel, gotMem.Items[i].Tags)
				}
			}
		})
	}

	// 单独断言大小写敏感标签查询结果精确
	goUpper := sqlGallery.List(ListQuery{Tag: "Go", Limit: 10, Now: fixedNow})
	goLower := sqlGallery.List(ListQuery{Tag: "go", Limit: 10, Now: fixedNow})
	if goUpper.Total != 2 || goLower.Total != 1 {
		t.Fatalf("case-sensitive tag counts: Go=%d (want 2), go=%d (want 1)", goUpper.Total, goLower.Total)
	}
	// 单独断言 100% 字面量搜索只命中 dog_100%_beta.png
	pctRes := sqlGallery.List(ListQuery{Search: "100%", Limit: 10, Now: fixedNow})
	if pctRes.Total != 1 || pctRes.Items[0].Rel != "2026/12/21/dog_100%_beta.png" {
		t.Fatalf("escaped %% search returned unexpected items: %+v", pctRes.Items)
	}
}

// TestSQLCatalogReconcileLocalBlobsAndP4ReplicaContract 验证 Q2 与 P4 副本契约：
//  1. 仅业务数据恢复（缺本地原图）后执行 ReconcileLocalBlobs：保留索引与 OwnerKeyID，标记 local_available=false, replica_status=missing_local；
//  2. 放入篡改文件（SHA-256 不匹配）：保持 missing_local；
//  3. 补齐正确原图后再次 ReconcileLocalBlobs：恢复 local_available=true, replica_status=available；
//  4. 具备已核验 WebDAV 副本时缺本地文件保持 replica_status=synced；本地就绪且待补传（pending_sync）保留 pending_sync。
func TestSQLCatalogReconcileLocalBlobsAndP4ReplicaContract(t *testing.T) {
	store := openTestMediaSQLStore(t)
	catalog, err := NewSQLCatalog(store)
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := NewLocalBlobStore(filepath.Join(t.TempDir(), "images"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	goodPNG := makeValidPNG(t, 8, 8, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	goodSum := sha256.Sum256(goodPNG)
	goodHex := hex.EncodeToString(goodSum[:])

	relLocal := "2026/12/27/q2_restore.png"
	relWebDAV := "2026/12/27/p4_webdav_only.png"
	relPendingSync := "2026/12/27/p4_pending_sync.png"

	if err := catalog.Upsert(MediaMetadata{
		Rel:       relLocal,
		Size:      int64(len(goodPNG)),
		Local:     true,
		SHA256:    goodHex,
		TaskID:    "task-q2",
		Extra:     map[string]any{"api_key_id": "key-q2-owner"},
		CreatedAt: "2026-12-27 10:00:00",
	}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Upsert(MediaMetadata{
		Rel:           relWebDAV,
		Local:         false,
		WebDAV:        true,
		Storage:       "webdav",
		RemoteURL:     "https://dav.example/p4_webdav_only.png",
		ReplicaStatus: ReplicaStatusSynced,
		Extra:         map[string]any{"api_key_id": "key-dav-owner"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := blobs.Save(relPendingSync, goodPNG); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Upsert(MediaMetadata{
		Rel:           relPendingSync,
		Local:         true,
		WebDAV:        false,
		SHA256:        goodHex,
		ReplicaStatus: ReplicaStatusPendingSync,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. 业务数据包恢复完成但本地原图尚未拷贝：relLocal 标为 missing_local，保留索引与 OwnerKeyID。
	avail, missing, err := catalog.ReconcileLocalBlobs(ctx, blobs)
	if err != nil {
		t.Fatalf("ReconcileLocalBlobs #1 failed: %v", err)
	}
	if avail != 1 || missing != 2 {
		t.Fatalf("reconcile #1: available=%d missing=%d, want 1 and 2", avail, missing)
	}

	mLocal, ok := catalog.Get(relLocal)
	if !ok || mLocal.Local || mLocal.ReplicaStatus != ReplicaStatusMissingLocal || asString(mLocal.Extra["api_key_id"]) != "key-q2-owner" {
		t.Fatalf("relLocal after missing reconcile = %+v extra=%+v", mLocal, mLocal.Extra)
	}
	mDav, ok := catalog.Get(relWebDAV)
	if !ok || mDav.Local || !mDav.WebDAV || mDav.ReplicaStatus != ReplicaStatusSynced {
		t.Fatalf("relWebDAV must remain synced when WebDAV replica is available: %+v", mDav)
	}
	mSync, ok := catalog.Get(relPendingSync)
	if !ok || !mSync.Local || mSync.ReplicaStatus != ReplicaStatusPendingSync {
		t.Fatalf("relPendingSync must preserve pending_sync status: %+v", mSync)
	}

	missingList, err := catalog.ListByReplicaStatus(ctx, ReplicaStatusMissingLocal, 10, 0)
	if err != nil || len(missingList) != 1 || missingList[0].Rel != relLocal {
		t.Fatalf("ListByReplicaStatus(missing_local) = %+v err=%v", missingList, err)
	}

	// 2. 放入内容不匹配（SHA-256 校验失败）的文件 -> 仍保持 missing_local，不错误开放。
	if err := blobs.Save(relLocal, []byte("corrupted-file-bytes")); err != nil {
		t.Fatal(err)
	}
	avail, missing, err = catalog.ReconcileLocalBlobs(ctx, blobs)
	if err != nil {
		t.Fatalf("ReconcileLocalBlobs #2 failed: %v", err)
	}
	if avail != 1 || missing != 2 {
		t.Fatalf("reconcile #2 with tampered blob: available=%d missing=%d, want 1 and 2", avail, missing)
	}
	mLocal, _ = catalog.Get(relLocal)
	if mLocal.Local || mLocal.ReplicaStatus != ReplicaStatusMissingLocal {
		t.Fatalf("tampered blob must stay missing_local: %+v", mLocal)
	}

	// 3. 放入正确的原始原图 -> 核验通过并恢复 available，归属与 TaskID 仍完整保留。
	if err := blobs.Save(relLocal, goodPNG); err != nil {
		t.Fatal(err)
	}
	avail, missing, err = catalog.ReconcileLocalBlobs(ctx, blobs)
	if err != nil {
		t.Fatalf("ReconcileLocalBlobs #3 failed: %v", err)
	}
	if avail != 2 || missing != 1 {
		t.Fatalf("reconcile #3 after placing valid blob: available=%d missing=%d, want 2 and 1", avail, missing)
	}
	mLocal, _ = catalog.Get(relLocal)
	if !mLocal.Local || mLocal.ReplicaStatus != ReplicaStatusAvailable || asString(mLocal.Extra["api_key_id"]) != "key-q2-owner" || mLocal.TaskID != "task-q2" {
		t.Fatalf("relLocal after valid restore = %+v extra=%+v", mLocal, mLocal.Extra)
	}

	// 4. P4 UpdateReplicaState 更新远端同步状态不破坏 OwnerKeyID/SHA256。
	if err := catalog.UpdateReplicaState(ctx, relLocal, ReplicaState{
		StorageMode:     "both",
		LocalAvailable:  true,
		WebDAVAvailable: true,
		RemoteURL:       "https://dav.example/q2_restore.png",
		ReplicaStatus:   ReplicaStatusSynced,
	}); err != nil {
		t.Fatalf("UpdateReplicaState failed: %v", err)
	}
	mLocal, _ = catalog.Get(relLocal)
	if !mLocal.WebDAV || mLocal.RemoteURL != "https://dav.example/q2_restore.png" || mLocal.ReplicaStatus != ReplicaStatusSynced || asString(mLocal.Extra["api_key_id"]) != "key-q2-owner" {
		t.Fatalf("relLocal after UpdateReplicaState = %+v extra=%+v", mLocal, mLocal.Extra)
	}
}

// TestSQLTagStoreCaseSensitivity 验证 SQLTagStore 在 rel_hash + tag_hash 下严格区分大小写并保留顺序。
func TestSQLTagStoreCaseSensitivity(t *testing.T) {
	store := openTestMediaSQLStore(t)
	tags, err := NewSQLTagStore(store)
	if err != nil {
		t.Fatal(err)
	}

	rel1 := "2026/12/27/a.png"
	rel2 := "2026/12/27/b.png"

	got, err := tags.Set(rel1, []string{"Go", "go", "GO", " Go ", ""})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"Go", "go", "GO"}) {
		t.Fatalf("Set result = %#v, want [Go go GO]", got)
	}
	if !reflect.DeepEqual(tags.Get(rel1), []string{"Go", "go", "GO"}) {
		t.Fatalf("Get result = %#v", tags.Get(rel1))
	}

	if _, err := tags.Add(rel2, "Go", "rust"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tags.List(), []string{"GO", "Go", "go", "rust"}) {
		t.Fatalf("List() = %#v, want [GO Go go rust]", tags.List())
	}

	rem, err := tags.Remove(rel1, "go")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rem, []string{"Go", "GO"}) {
		t.Fatalf("after Remove(go) = %#v, want [Go GO]", rem)
	}

	deletedCnt, err := tags.DeleteTag("Go")
	if err != nil {
		t.Fatal(err)
	}
	if deletedCnt != 2 {
		t.Fatalf("DeleteTag(Go) count = %d, want 2", deletedCnt)
	}
	if !reflect.DeepEqual(tags.Get(rel1), []string{"GO"}) {
		t.Fatalf("rel1 after DeleteTag(Go) = %#v, want [GO]", tags.Get(rel1))
	}
	if !reflect.DeepEqual(tags.Get(rel2), []string{"rust"}) {
		t.Fatalf("rel2 after DeleteTag(Go) = %#v, want [rust]", tags.Get(rel2))
	}
}

// TestSQLGalleryTagDomainCASIdempotencyNoOpAndRestart 验证 SQLGalleryTagDomain 全部事务与契约语义：
//  1. 校验图片存在于 jm_gallery_items（缺失返回 *GalleryNotFoundError，WebDAV-only 记录可正常打标与读取）；
//  2. expected_generation 乐观 CAS 校验（冲突返回 *GalleryGenerationConflictError）；
//  3. 真正 no-op（同标签 set、删除未命中 tag）不推进 jm_domain_meta generation、不占用幂等键、不触发审计；
//  4. 幂等重放与同键异载冲突（*GalleryIdempotencyConflictError）；
//  5. 重启 / Reload 后 generation 从 jm_domain_meta(gallery) 精确恢复。
func TestSQLGalleryTagDomainCASIdempotencyNoOpAndRestart(t *testing.T) {
	store := openTestMediaSQLStore(t)
	catalog, err := NewSQLCatalog(store)
	if err != nil {
		t.Fatal(err)
	}
	tagStore, err := NewSQLTagStore(store)
	if err != nil {
		t.Fatal(err)
	}
	domain, err := NewSQLGalleryTagDomain(store)
	if err != nil {
		t.Fatal(err)
	}

	var audits []GalleryAuditEvent
	domain.SetAuditFunc(func(ev GalleryAuditEvent) {
		audits = append(audits, ev)
	})

	ctx := context.Background()
	actor := GalleryActor{ID: "admin", RequestID: "req-1", TraceID: "trace-1"}

	if err := catalog.Upsert(MediaMetadata{Rel: "2026/12/27/a.png", Local: true}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Upsert(MediaMetadata{Rel: "2026/12/27/b.png", Local: true}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Upsert(MediaMetadata{Rel: "2026/12/27/dav.png", Local: false, WebDAV: true}); err != nil {
		t.Fatal(err)
	}

	// 1. 不存在的图片返回 *GalleryNotFoundError，且不推进 generation。
	if _, err := domain.SetTags(ctx, "2026/12/27/missing.png", []string{"x"}, GalleryWriteMeta{}, actor); err == nil {
		t.Fatal("expected not found for missing image")
	} else {
		var nf *GalleryNotFoundError
		if !errors.As(err, &nf) {
			t.Fatalf("expected *GalleryNotFoundError, got %T: %v", err, err)
		}
	}
	if domain.Generation() != 0 {
		t.Fatalf("generation = %d, want 0", domain.Generation())
	}

	// 2. 首次设置标签：generation 0 -> 1，幂等键记录，触发 1 次审计。
	res1, err := domain.SetTags(ctx, "2026/12/27/a.png", []string{"Go", "go", "Go"}, GalleryWriteMeta{
		ExpectedGeneration: u64p(0),
		IdempotencyKey:     "idem-tag-1",
	}, actor)
	if err != nil {
		t.Fatalf("SetTags #1 failed: %v", err)
	}
	if res1.Generation != 1 || res1.PreviousGeneration != 0 || res1.CurrentGeneration != 1 || res1.Idempotent {
		t.Fatalf("unexpected res1: %+v", res1)
	}
	if strings.Join(res1.Tags, ",") != "Go,go" {
		t.Fatalf("normalized tags = %#v", res1.Tags)
	}
	if len(audits) != 1 {
		t.Fatalf("audits len = %d, want 1", len(audits))
	}

	// 3. 同幂等键重放返回 Idempotent=true（不推进 generation、不新增审计）；异载返回 *GalleryIdempotencyConflictError。
	replay, err := domain.SetTags(ctx, "2026/12/27/a.png", []string{"Go", "go"}, GalleryWriteMeta{IdempotencyKey: "idem-tag-1"}, actor)
	if err != nil {
		t.Fatalf("replay SetTags failed: %v", err)
	}
	if !replay.Idempotent || replay.Generation != 1 || len(audits) != 1 {
		t.Fatalf("unexpected replay: %+v audits=%d", replay, len(audits))
	}
	if _, err := domain.SetTags(ctx, "2026/12/27/a.png", []string{"other"}, GalleryWriteMeta{IdempotencyKey: "idem-tag-1"}, actor); err == nil {
		t.Fatal("expected idempotency conflict")
	} else {
		var ic *GalleryIdempotencyConflictError
		if !errors.As(err, &ic) {
			t.Fatalf("expected *GalleryIdempotencyConflictError, got %T: %v", err, err)
		}
	}

	// 4. expected_generation CAS 冲突 -> *GalleryGenerationConflictError。
	if _, err := domain.SetTags(ctx, "2026/12/27/b.png", []string{"Go"}, GalleryWriteMeta{ExpectedGeneration: u64p(99)}, actor); err == nil {
		t.Fatal("expected generation conflict")
	} else {
		var gc *GalleryGenerationConflictError
		if !errors.As(err, &gc) || gc.Expected != 99 || gc.Current != 1 {
			t.Fatalf("unexpected generation conflict error: %T %+v", err, err)
		}
	}

	// 5. 真正 no-op（同标签集 & 删除不存在的标签）：generation 维持 1、不占幂等键、不触发审计。
	noopSet, err := domain.SetTags(ctx, "2026/12/27/a.png", []string{"Go", "go"}, GalleryWriteMeta{IdempotencyKey: "idem-noop"}, actor)
	if err != nil {
		t.Fatalf("no-op SetTags failed: %v", err)
	}
	if noopSet.Generation != 1 || noopSet.PreviousGeneration != 1 || domain.Generation() != 1 || len(audits) != 1 {
		t.Fatalf("no-op SetTags must not advance generation or audit: %+v audits=%d", noopSet, len(audits))
	}
	// 验证 idem-noop 未被占用（随后携带不同操作可正常提交）。
	noopDel, err := domain.DeleteTag(ctx, "absent-tag", GalleryWriteMeta{IdempotencyKey: "idem-noop"}, actor)
	if err != nil {
		t.Fatalf("no-op DeleteTag failed: %v", err)
	}
	if noopDel.RemovedFrom != 0 || noopDel.Generation != 1 || domain.Generation() != 1 || len(audits) != 1 {
		t.Fatalf("no-op DeleteTag must not advance generation: %+v", noopDel)
	}

	// 6. 实际 DeleteTag("Go") 仅删大小写精确匹配的 "Go" 并推进 generation 1 -> 2，保留 "go"。
	delRes, err := domain.DeleteTag(ctx, "Go", GalleryWriteMeta{ExpectedGeneration: u64p(1), IdempotencyKey: "idem-noop"}, actor)
	if err != nil {
		t.Fatalf("DeleteTag(Go) failed: %v", err)
	}
	if delRes.RemovedFrom != 1 || delRes.Generation != 2 || delRes.PreviousGeneration != 1 {
		t.Fatalf("unexpected delRes: %+v", delRes)
	}
	if !reflect.DeepEqual(tagStore.Get("2026/12/27/a.png"), []string{"go"}) {
		t.Fatalf("remaining tags = %#v, want [go]", tagStore.Get("2026/12/27/a.png"))
	}

	// 7. 重启新建 SQLGalleryTagDomain & Reload：持久化 generation 从 jm_domain_meta 精确恢复为 2。
	restarted, err := NewSQLGalleryTagDomain(store)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.Generation() != 2 {
		t.Fatalf("restarted Generation() = %d, want 2", restarted.Generation())
	}
	if err := restarted.Reload(ctx); err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	if restarted.Generation() != 2 {
		t.Fatalf("restarted Generation() after Reload = %d, want 2", restarted.Generation())
	}

	// 8. P4 回归（F-06）：WebDAV-only 图库记录（local_available=false, webdav_available=true）可正常打标并读取。
	davRes, err := restarted.SetTags(ctx, "2026/12/27/dav.png", []string{"Cloud", "WebDAV"}, GalleryWriteMeta{
		ExpectedGeneration: u64p(2),
		IdempotencyKey:     "idem-tag-dav",
	}, actor)
	if err != nil {
		t.Fatalf("SetTags on webdav-only image failed: %v", err)
	}
	if davRes.Generation != 3 || davRes.PreviousGeneration != 2 || !reflect.DeepEqual(davRes.Tags, []string{"Cloud", "WebDAV"}) {
		t.Fatalf("unexpected webdav-only SetTags result: %+v", davRes)
	}
	if gotDavTags := tagStore.Get("2026/12/27/dav.png"); !reflect.DeepEqual(gotDavTags, []string{"Cloud", "WebDAV"}) {
		t.Fatalf("tagStore.Get(dav.png) = %#v, want [Cloud WebDAV]", gotDavTags)
	}
}

// TestGalleryAndSQLTagStoreListStrictPropagatesDBErrors 验证 W2 回归修复：
// Gallery.ListStrict 与 SQLTagStore.ListStrict 在底层 SQLStore 关闭后必须显式返回非 nil 错误，
// 绝不以空列表静默遮蔽存储故障，同时保留旧 List() 方法的向后兼容性。
func TestGalleryAndSQLTagStoreListStrictPropagatesDBErrors(t *testing.T) {
	store := openTestMediaSQLStore(t)
	catalog, err := NewSQLCatalog(store)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := NewSQLTagStore(store)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if err := catalog.Upsert(MediaMetadata{
		Rel:       "2026/12/27/strict_check.png",
		Size:      128,
		CreatedAt: "2026-12-27 12:00:00",
		Date:      "2026-12-27",
		Type:      TypeImage,
		Local:     true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tags.Set("2026/12/27/strict_check.png", []string{"StrictTag"}); err != nil {
		t.Fatal(err)
	}

	sqlGallery := Gallery{Catalog: catalog, Tags: tags}
	resp, err := sqlGallery.ListStrict(ctx, ListQuery{Limit: 10})
	if err != nil || resp.Total != 1 {
		t.Fatalf("open store Gallery.ListStrict = total:%d err:%v", resp.Total, err)
	}
	tagList, err := tags.ListStrict(ctx)
	if err != nil || !reflect.DeepEqual(tagList, []string{"StrictTag"}) {
		t.Fatalf("open store SQLTagStore.ListStrict = %v err:%v", tagList, err)
	}

	// 关闭底层 SQLStore 模拟数据库故障。
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	// 1. SQLCatalog + SQLTagStore（PagedCatalog 委托路径）必须返回错误。
	if _, err := sqlGallery.ListStrict(ctx, ListQuery{Limit: 10}); err == nil {
		t.Fatal("expected non-nil error from Gallery.ListStrict(SQLCatalog+SQLTagStore) on closed SQLStore")
	}
	// 2. SQLCatalog + nil TagStore 必须返回错误。
	if _, err := (Gallery{Catalog: catalog}).ListStrict(ctx, ListQuery{Limit: 10}); err == nil {
		t.Fatal("expected non-nil error from Gallery.ListStrict(SQLCatalog+nil) on closed SQLStore")
	}
	// 3. MemoryCatalog + SQLTagStore（非委托路径）也必须传播 SQLTagStore 错误。
	memCat := NewMemoryCatalog()
	_ = memCat.Upsert(MediaMetadata{Rel: "2026/12/27/mem.png", Local: true})
	if _, err := (Gallery{Catalog: memCat, Tags: tags}).ListStrict(ctx, ListQuery{Limit: 10}); err == nil {
		t.Fatal("expected non-nil error from Gallery.ListStrict(MemoryCatalog+SQLTagStore) on closed SQLStore")
	}
	// 4. SQLTagStore.ListStrict 必须返回错误。
	if _, err := tags.ListStrict(ctx); err == nil {
		t.Fatal("expected non-nil error from SQLTagStore.ListStrict on closed SQLStore")
	}
	// 5. 旧 List() 方法保持向后兼容（不 panic、返回空结果）。
	if got := sqlGallery.List(ListQuery{Limit: 10}); got.Total != 0 {
		t.Fatalf("legacy Gallery.List on closed store returned total=%d, want 0", got.Total)
	}
	if got := tags.List(); len(got) != 0 {
		t.Fatalf("legacy SQLTagStore.List on closed store returned %v, want empty", got)
	}
}

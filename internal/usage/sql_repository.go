// Package usage 提供基于共享 *storage.SQLStore（SQLite / MySQL / PostgreSQL）的
// 渠道用量持久化仓储实现（SQLUsageDomain）。
//
// 核心不变量：
//   - 唯一结算标识由 entry_id_hash = SHA-256(entry_id) 强制大小写敏感唯一（uk_jm_usage_entry_hash），
//     同 entry_id 重复追加为幂等 no-op（不双写、不推进 generation）；
//   - 所有写操作使用短事务 store.WithTx，禁止在事务内持有外部网络或文件重 I/O；
//   - RunRetention 先生成幂等日聚合行（daily-agg:...，is_aggregate=true 永不删除），再删除过期明细；
//     无过期明细时为纯 no-op，不推进 generation、不占用 idempotency_key；
//   - Query 与 SummarizeByAPIKey 均走索引查询，数据库异常如实返回错误，绝不静默返回空切片掩盖故障。
package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	// sqlUsageDeleteChunkSize 控制按 seq_id 批量删除过期明细时的单批参数数量，避免跨库触及 SQL 占位符上限。
	sqlUsageDeleteChunkSize = 500
)

// SQLUsageDomain 是基于共享 SQLStore 的渠道用量事务域，实现 UsageRepository 及 P3 原子结算辅助端口。
type SQLUsageDomain struct {
	store *storage.SQLStore

	// writeMu 串行管理写操作（Append / RunRetention），避免无意义的同域 generation 竞态；
	// 读查询（Query / SummarizeByAPIKey）与外部短事务（AppendInTx）不受 writeMu 阻塞。
	writeMu sync.Mutex

	mu        sync.Mutex
	gen       uint64
	idem      map[string]usageIdemRecord
	idemOrder []string
	audit     AuditFunc
	now       func() time.Time
}

// NewSQLUsageDomain 构造 SQL 渠道用量仓储，并从 jm_domain_meta 加载初始 generation。
func NewSQLUsageDomain(ctx context.Context, store *storage.SQLStore) (*SQLUsageDomain, error) {
	if store == nil || store.DB() == nil {
		return nil, &UsageWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	gen, err := store.GetDomainGeneration(ctx, storage.DomainChannelUsage)
	if err != nil {
		return nil, fmt.Errorf("usage sql init: %w", err)
	}
	return &SQLUsageDomain{
		store: store,
		gen:   gen,
		idem:  map[string]usageIdemRecord{},
		now:   time.Now,
	}, nil
}

// WithClock 注入可控时钟（供测试精确验证保留截止时间与日聚合边界）。
func (d *SQLUsageDomain) WithClock(now func() time.Time) *SQLUsageDomain {
	if d != nil && now != nil {
		d.mu.Lock()
		d.now = now
		d.mu.Unlock()
	}
	return d
}

// SetAuditFunc 绑定可选审计回调；回调在锁与事务外同步触发，不得回调本域写方法。
func (d *SQLUsageDomain) SetAuditFunc(fn AuditFunc) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.audit = fn
	d.mu.Unlock()
}

func (d *SQLUsageDomain) nowUTC() time.Time {
	d.mu.Lock()
	fn := d.now
	d.mu.Unlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

func (d *SQLUsageDomain) emitAudit(ev *AuditEvent) {
	if d == nil || ev == nil {
		return
	}
	d.mu.Lock()
	fn := d.audit
	current := d.gen
	d.mu.Unlock()
	if fn != nil {
		emitted := *ev
		emitted.CurrentGeneration = current
		fn(emitted)
	}
}

// Generation 返回 usage 域当前持久化单调 generation，主动从 jm_domain_meta 同步最新已提交版本，
// 避免外部生图结算经 AppendInTx 推进数据库 generation 后内存缓存永久停滞在旧值（如 0）。
func (d *SQLUsageDomain) Generation() uint64 {
	if d == nil {
		return 0
	}
	if d.store != nil && d.store.DB() != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		dbGen, err := d.store.GetDomainGeneration(ctx, storage.DomainChannelUsage)
		cancel()
		if err == nil {
			d.mu.Lock()
			d.gen = dbGen
			d.mu.Unlock()
			return dbGen
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gen
}

// Reload 从 jm_domain_meta 重新同步持久化 generation，并清空过期的进程内幂等缓存（用于恢复切换后刷新状态）。
func (d *SQLUsageDomain) Reload(ctx context.Context) error {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return &UsageWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	gen, err := d.store.GetDomainGeneration(ctx, storage.DomainChannelUsage)
	if err != nil {
		return fmt.Errorf("usage sql reload: %w", err)
	}
	d.mu.Lock()
	d.gen = gen
	d.idem = map[string]usageIdemRecord{}
	d.idemOrder = nil
	d.mu.Unlock()
	return nil
}

// Append 追加一条归一化并脱敏后的用量流水到 jm_channel_usage：
//   - 通过 entry_id_hash = SHA-256(entry_id) 保证大小写敏感唯一结算；
//   - 若 entry_id 已存在，返回幂等 no-op（Idempotent: true，不双写、不推进 generation、不占 idempotency_key）；
//   - 支持 expected_generation 乐观并发校验与有界进程内 idempotency_key 幂等重放/冲突检测。
func (d *SQLUsageDomain) Append(ctx context.Context, raw Entry, meta WriteMeta, actor Actor) (AppendResult, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return AppendResult{}, &UsageWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return AppendResult{}, err
	}
	normalized, ok := Normalize(raw, d.nowUTC().Unix())
	if !ok {
		return AppendResult{}, &UsageValidationError{
			Message: "usage entry 缺少必填字段（trace_id/channel/account_id）或 action/result 非法",
		}
	}

	itemMap := entryToMap(normalized)
	row, err := entryToUsageRow(normalized, itemMap)
	if err != nil {
		return AppendResult{}, err
	}
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := usageFingerprint(actor.ID, "append_usage", itemMap)

	d.writeMu.Lock()
	defer d.writeMu.Unlock()

	if err := ctx.Err(); err != nil {
		return AppendResult{}, err
	}

	d.mu.Lock()
	rec, idemErr := d.checkIdemLocked(key, actor.ID, fp)
	d.mu.Unlock()
	if idemErr != nil {
		return AppendResult{}, idemErr
	}
	if rec != nil {
		return AppendResult{
			Item:               cloneUsageMap(rec.Item),
			Generation:         rec.Generation,
			CurrentGeneration:  d.Generation(),
			PreviousGeneration: rec.PreviousGeneration,
			Idempotent:         true,
			Degraded:           rec.Degraded,
			SnapshotID:         rec.SnapshotID,
		}, nil
	}

	var (
		inserted     bool
		prevGen      uint64
		nextGen      uint64
		existingItem map[string]any
		conflictErr  *UsageGenerationConflictError
		casRace      bool
	)

	nowMs := d.nowUTC().UnixMilli()
	txErr := d.store.WithTx(ctx, func(tx *gorm.DB) error {
		curGen, readErr := readDomainGenerationInTx(tx, storage.DomainChannelUsage)
		if readErr != nil {
			return readErr
		}
		prevGen = curGen
		if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != curGen {
			conflictErr = &UsageGenerationConflictError{
				Domain:   "usage",
				Expected: *meta.ExpectedGeneration,
				Current:  curGen,
			}
			return conflictErr
		}

		res := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "entry_id_hash"}},
			DoNothing: true,
		}).Create(&row)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			// 同 entry_id 已存在：读回已持久化条目并返回纯 no-op（不推进 generation、跳过同事务审计避免去重重放多写审计行）。
			var existing storage.ChannelUsageRow
			if err := tx.Where("entry_id_hash = ?", row.EntryIDHash).First(&existing).Error; err == nil {
				existingItem = usageRowToMap(existing)
			} else {
				existingItem = itemMap
			}
			inserted = false
			nextGen = curGen
			return nil
		}

		inserted = true
		if meta.ExpectedGeneration != nil {
			p, n, genErr := d.store.NextDomainGeneration(tx, storage.DomainChannelUsage, nowMs)
			if genErr != nil {
				if errors.Is(genErr, storage.ErrGenerationConflict) {
					casRace = true
				}
				return genErr
			}
			if p != *meta.ExpectedGeneration {
				conflictErr = &UsageGenerationConflictError{
					Domain:   "usage",
					Expected: *meta.ExpectedGeneration,
					Current:  p,
				}
				return conflictErr
			}
			prevGen, nextGen = p, n
		} else {
			p, n, genErr := bumpDomainGenerationAtomicInTx(tx, storage.DomainChannelUsage, nowMs)
			if genErr != nil {
				return genErr
			}
			prevGen, nextGen = p, n
		}
		return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "usage",
			TargetID:    row.EntryID,
			TargetLabel: normalized.Channel + "/" + normalized.Action,
			ScopeKind:   "single",
			Diff: map[string]any{
				"channel":  normalized.Channel,
				"action":   normalized.Action,
				"result":   normalized.Result,
				"inserted": true,
			},
			Summary: fmt.Sprintf("追加渠道用量记录 %s/%s", normalized.Channel, normalized.Action),
		})
	})
	if conflictErr != nil {
		d.mu.Lock()
		d.gen = conflictErr.Current
		d.mu.Unlock()
		return AppendResult{}, conflictErr
	}
	if casRace || errors.Is(txErr, storage.ErrGenerationConflict) {
		current := prevGen
		if dbGen, gErr := d.store.GetDomainGeneration(ctx, storage.DomainChannelUsage); gErr == nil {
			current = dbGen
		}
		d.mu.Lock()
		d.gen = current
		d.mu.Unlock()
		expected := prevGen
		if meta.ExpectedGeneration != nil {
			expected = *meta.ExpectedGeneration
		}
		return AppendResult{}, &UsageGenerationConflictError{
			Domain:   "usage",
			Expected: expected,
			Current:  current,
		}
	}
	if txErr != nil {
		return AppendResult{}, txErr
	}

	d.mu.Lock()
	d.gen = nextGen
	if !inserted {
		d.mu.Unlock()
		return AppendResult{
			Item:               existingItem,
			Generation:         prevGen,
			CurrentGeneration:  prevGen,
			PreviousGeneration: prevGen,
			Idempotent:         true,
		}, nil
	}

	snapshotID := row.EntryIDHash
	if key != "" {
		d.storeIdemLocked(key, usageIdemRecord{
			Actor:              actor.ID,
			Fingerprint:        fp,
			Op:                 "append_usage",
			Item:               cloneUsageMap(itemMap),
			Generation:         nextGen,
			PreviousGeneration: prevGen,
			SnapshotID:         snapshotID,
		})
	}
	d.mu.Unlock()

	result := AppendResult{
		Item:               itemMap,
		Generation:         nextGen,
		CurrentGeneration:  nextGen,
		PreviousGeneration: prevGen,
		Idempotent:         false,
		SnapshotID:         snapshotID,
	}
	d.emitAudit(&AuditEvent{
		Domain:             "usage",
		Action:             "append_usage",
		Actor:              actor.ID,
		Fingerprint:        fp,
		Count:              1,
		Generation:         nextGen,
		CurrentGeneration:  nextGen,
		PreviousGeneration: prevGen,
		SnapshotID:         snapshotID,
		RequestID:          actor.RequestID,
		TraceID:            actor.TraceID,
		Result:             "ok",
	})
	return result, nil
}

// AppendInTx 允许调用方（如 ImageService 结算提交）在同一个 SQLStore.WithTx 事务内原子写入
// 唯一用量结算记录，确保任务状态跃迁与用量入账同提交、同回滚、同去重。
// 若同 entry_id 已存在则返回 inserted=false 且不双写、不报错。
func (d *SQLUsageDomain) AppendInTx(tx *gorm.DB, raw Entry) (inserted bool, item map[string]any, err error) {
	if d == nil || d.store == nil {
		return false, nil, &UsageWriteNotEnabledError{}
	}
	if tx == nil {
		return false, nil, &UsageUnavailableError{Err: errors.New("usage: nil transaction")}
	}
	normalized, ok := Normalize(raw, d.nowUTC().Unix())
	if !ok {
		return false, nil, &UsageValidationError{
			Message: "usage entry 缺少必填字段（trace_id/channel/account_id）或 action/result 非法",
		}
	}
	itemMap := entryToMap(normalized)
	row, err := entryToUsageRow(normalized, itemMap)
	if err != nil {
		return false, nil, err
	}
	res := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "entry_id_hash"}},
		DoNothing: true,
	}).Create(&row)
	if res.Error != nil {
		return false, nil, res.Error
	}
	if res.RowsAffected == 0 {
		var existing storage.ChannelUsageRow
		if findErr := tx.Where("entry_id_hash = ?", row.EntryIDHash).First(&existing).Error; findErr == nil {
			return false, usageRowToMap(existing), nil
		}
		return false, itemMap, nil
	}
	if _, _, genErr := bumpDomainGenerationAtomicInTx(tx, storage.DomainChannelUsage, d.nowUTC().UnixMilli()); genErr != nil {
		return false, nil, genErr
	}
	return true, itemMap, nil
}

// RunRetention 在短事务内对 ts < cutoffTS 的非聚合明细按 UTC 日生成幂等日聚合行（daily-agg:...），
// 永久保留全部聚合行并删除过期明细；若没有任何变更则为纯 no-op（不推进 generation、不占 idempotency_key）。
func (d *SQLUsageDomain) RunRetention(ctx context.Context, retentionDays int, meta WriteMeta, actor Actor) (RetentionResult, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return RetentionResult{}, &UsageWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return RetentionResult{}, err
	}

	days := retentionDays
	if days <= 0 {
		days = DefaultRetentionDays
	}
	if days > MaxRetentionDays {
		days = MaxRetentionDays
	}
	now := d.nowUTC()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	cutoff := todayStart.AddDate(0, 0, -days)
	cutoffTS := float64(cutoff.Unix())

	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := usageFingerprint(actor.ID, "retention_usage", map[string]any{"retention_days": days})

	d.writeMu.Lock()
	defer d.writeMu.Unlock()

	if err := ctx.Err(); err != nil {
		return RetentionResult{}, err
	}

	d.mu.Lock()
	rec, idemErr := d.checkIdemLocked(key, actor.ID, fp)
	d.mu.Unlock()
	if idemErr != nil {
		return RetentionResult{}, idemErr
	}
	if rec != nil {
		return RetentionResult{
			RetentionDays:        rec.RetentionDays,
			CutoffTS:             rec.CutoffTS,
			DaysProcessed:        rec.DaysProcessed,
			AggregateRowsWritten: rec.AggregateRowsWritten,
			Deleted:              rec.Deleted,
			Generation:           rec.Generation,
			CurrentGeneration:    d.Generation(),
			PreviousGeneration:   rec.PreviousGeneration,
			Idempotent:           true,
			Degraded:             rec.Degraded,
			SnapshotID:           rec.SnapshotID,
		}, nil
	}

	var (
		prevGen       uint64
		nextGen       uint64
		daysProcessed int
		written       int
		deleted       int
		conflictErr   *UsageGenerationConflictError
		casRace       bool
	)

	nowMs := now.UnixMilli()
	txErr := d.store.WithTx(ctx, func(tx *gorm.DB) error {
		curGen, readErr := readDomainGenerationInTx(tx, storage.DomainChannelUsage)
		if readErr != nil {
			return readErr
		}
		prevGen = curGen
		nextGen = curGen
		if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != curGen {
			conflictErr = &UsageGenerationConflictError{
				Domain:   "usage",
				Expected: *meta.ExpectedGeneration,
				Current:  curGen,
			}
			return conflictErr
		}

		var expired []storage.ChannelUsageRow
		if err := tx.Where("is_aggregate = ? AND ts < ?", false, cutoffTS).
			Order("ts ASC, seq_id ASC").
			Find(&expired).Error; err != nil {
			return err
		}
		if len(expired) == 0 {
			return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
				TargetType:  "usage",
				TargetID:    "retention",
				TargetLabel: "渠道用量保留归档",
				ScopeKind:   "global",
				Diff: map[string]any{
					"retention_days":         days,
					"days_processed":         0,
					"aggregate_rows_written": 0,
					"deleted":                0,
				},
				Summary:            fmt.Sprintf("执行用量保留归档（保留 %d 天，无过期明细）", days),
				SkipIdempotencyKey: true,
			})
		}

		// 按 UTC 日期分组过期明细，仅遍历真实存在数据的日期。
		dayOrder := make([]time.Time, 0)
		dayBuckets := make(map[string][]map[string]any)
		dayStarts := make(map[string]time.Time)
		seqIDs := make([]uint64, 0, len(expired))

		for _, row := range expired {
			seqIDs = append(seqIDs, row.SeqID)
			m := usageRowToMap(row)
			dayStart := startOfDayUTC(row.TS)
			dayKey := dayStart.Format("2006-01-02")
			if _, seen := dayStarts[dayKey]; !seen {
				dayStarts[dayKey] = dayStart
				dayOrder = append(dayOrder, dayStart)
			}
			dayBuckets[dayKey] = append(dayBuckets[dayKey], m)
		}
		sort.Slice(dayOrder, func(i, j int) bool { return dayOrder[i].Before(dayOrder[j]) })

		dayKeys := make([]string, 0, len(dayOrder))
		for _, ds := range dayOrder {
			dayKeys = append(dayKeys, ds.Format("2006-01-02"))
		}

		// 查出涉及日期已有的聚合行，严格遵循 daily-agg:... 幂等键语义，防止重复生成。
		existingAggTraceIDs := make(map[string]struct{})
		var existingAggs []storage.ChannelUsageRow
		if err := tx.Where("is_aggregate = ? AND day_key IN ?", true, dayKeys).
			Find(&existingAggs).Error; err != nil {
			return err
		}
		for _, agg := range existingAggs {
			m := usageRowToMap(agg)
			if tid := asString(m["trace_id"]); tid != "" {
				existingAggTraceIDs[tid] = struct{}{}
			}
			if agg.TraceID != "" {
				existingAggTraceIDs[agg.TraceID] = struct{}{}
			}
		}

		for _, ds := range dayOrder {
			dayKey := ds.Format("2006-01-02")
			dayStartTS := float64(ds.Unix())
			dayEndTS := float64(ds.Add(24 * time.Hour).Unix())
			aggRows := aggregateUsageMaps(dayBuckets[dayKey], dayStartTS, dayEndTS)
			daysProcessed++
			for _, aggSpec := range aggRows {
				traceKey := aggregateTraceID(dayKey, aggSpec)
				if _, exists := existingAggTraceIDs[traceKey]; exists {
					continue
				}
				aggEntry := aggregateEntry(dayKey, dayStartTS, aggSpec)
				// 使用确定性 daily-agg 键作为聚合行的 Entry.ID，与 uk_jm_usage_entry_hash 联合保障跨重启幂等。
				aggEntry.ID = traceKey
				aggMap := entryToMap(aggEntry)
				dbRow, convErr := entryToUsageRow(aggEntry, aggMap)
				if convErr != nil {
					return convErr
				}
				dbRow.IsAggregate = true
				dbRow.DayKey = dayKey

				res := tx.Clauses(clause.OnConflict{
					Columns:   []clause.Column{{Name: "entry_id_hash"}},
					DoNothing: true,
				}).Create(&dbRow)
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected > 0 {
					written++
					existingAggTraceIDs[traceKey] = struct{}{}
				}
			}
		}

		// 分批仅删除本次已汇总的过期明细行（显式附加 is_aggregate = false 防误删聚合行）。
		for start := 0; start < len(seqIDs); start += sqlUsageDeleteChunkSize {
			end := start + sqlUsageDeleteChunkSize
			if end > len(seqIDs) {
				end = len(seqIDs)
			}
			delRes := tx.Where("is_aggregate = ? AND seq_id IN ?", false, seqIDs[start:end]).
				Delete(&storage.ChannelUsageRow{})
			if delRes.Error != nil {
				return delRes.Error
			}
			deleted += int(delRes.RowsAffected)
		}

		if written > 0 || deleted > 0 {
			if meta.ExpectedGeneration != nil {
				p, n, genErr := d.store.NextDomainGeneration(tx, storage.DomainChannelUsage, nowMs)
				if genErr != nil {
					if errors.Is(genErr, storage.ErrGenerationConflict) {
						casRace = true
					}
					return genErr
				}
				if p != *meta.ExpectedGeneration {
					conflictErr = &UsageGenerationConflictError{
						Domain:   "usage",
						Expected: *meta.ExpectedGeneration,
						Current:  p,
					}
					return conflictErr
				}
				prevGen, nextGen = p, n
			} else {
				p, n, genErr := bumpDomainGenerationAtomicInTx(tx, storage.DomainChannelUsage, nowMs)
				if genErr != nil {
					return genErr
				}
				prevGen, nextGen = p, n
			}
		}
		return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "usage",
			TargetID:    "retention",
			TargetLabel: "渠道用量保留归档",
			ScopeKind:   "global",
			Diff: map[string]any{
				"retention_days":         days,
				"days_processed":         daysProcessed,
				"aggregate_rows_written": written,
				"deleted":                deleted,
			},
			Summary:            fmt.Sprintf("执行用量保留归档（保留 %d 天）：汇总 %d 天，新增聚合 %d，删除明细 %d", days, daysProcessed, written, deleted),
			SkipIdempotencyKey: written == 0 && deleted == 0,
		})
	})
	if conflictErr != nil {
		d.mu.Lock()
		d.gen = conflictErr.Current
		d.mu.Unlock()
		return RetentionResult{}, conflictErr
	}
	if casRace || errors.Is(txErr, storage.ErrGenerationConflict) {
		current := prevGen
		if dbGen, gErr := d.store.GetDomainGeneration(ctx, storage.DomainChannelUsage); gErr == nil {
			current = dbGen
		}
		d.mu.Lock()
		d.gen = current
		d.mu.Unlock()
		expected := prevGen
		if meta.ExpectedGeneration != nil {
			expected = *meta.ExpectedGeneration
		}
		return RetentionResult{}, &UsageGenerationConflictError{
			Domain:   "usage",
			Expected: expected,
			Current:  current,
		}
	}
	if txErr != nil {
		return RetentionResult{}, txErr
	}

	d.mu.Lock()
	d.gen = nextGen
	if written == 0 && deleted == 0 {
		d.mu.Unlock()
		return RetentionResult{
			RetentionDays:        days,
			CutoffTS:             cutoffTS,
			DaysProcessed:        daysProcessed,
			AggregateRowsWritten: 0,
			Deleted:              0,
			Generation:           prevGen,
			CurrentGeneration:    prevGen,
			PreviousGeneration:   prevGen,
		}, nil
	}

	snapshotID := storage.HashKeySHA256(fmt.Sprintf("retention:%d:%d:%d:%d", nextGen, int64(cutoffTS), written, deleted))
	if key != "" {
		d.storeIdemLocked(key, usageIdemRecord{
			Actor:                actor.ID,
			Fingerprint:          fp,
			Op:                   "retention_usage",
			RetentionDays:        days,
			CutoffTS:             cutoffTS,
			DaysProcessed:        daysProcessed,
			AggregateRowsWritten: written,
			Deleted:              deleted,
			Generation:           nextGen,
			PreviousGeneration:   prevGen,
			SnapshotID:           snapshotID,
		})
	}
	d.mu.Unlock()

	result := RetentionResult{
		RetentionDays:        days,
		CutoffTS:             cutoffTS,
		DaysProcessed:        daysProcessed,
		AggregateRowsWritten: written,
		Deleted:              deleted,
		Generation:           nextGen,
		CurrentGeneration:    nextGen,
		PreviousGeneration:   prevGen,
		SnapshotID:           snapshotID,
	}
	d.emitAudit(&AuditEvent{
		Domain:             "usage",
		Action:             "retention_usage",
		Actor:              actor.ID,
		Fingerprint:        fp,
		Count:              deleted,
		Generation:         nextGen,
		CurrentGeneration:  nextGen,
		PreviousGeneration: prevGen,
		SnapshotID:         snapshotID,
		RequestID:          actor.RequestID,
		TraceID:            actor.TraceID,
		Result:             "ok",
	})
	return result, nil
}

// Query 基于索引查询 jm_channel_usage，按 ts DESC, seq_id DESC 排序并严格受限于 DefaultUsageLimit/MaxUsageLimit。
// 数据库不可用或查询失败时如实返回错误，绝不以空切片掩盖数据库故障。
func (d *SQLUsageDomain) Query(ctx context.Context, q storage.UsageQuery) ([]map[string]any, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return nil, &UsageWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	tx := d.store.DB().WithContext(ctx).Model(&storage.ChannelUsageRow{})
	if acc := strings.TrimSpace(q.AccountID); acc != "" {
		tx = tx.Where("account_id = ?", truncateUTF8(acc, 128))
	}
	if traceID := strings.TrimSpace(q.TraceID); traceID != "" {
		tx = tx.Where("trace_id = ?", truncateUTF8(traceID, 128))
	}
	if ch := strings.TrimSpace(q.Channel); ch != "" {
		tx = tx.Where("channel = ?", truncateUTF8(ch, 32))
	}
	if op := strings.TrimSpace(q.Operation); op != "" {
		tx = tx.Where("action = ?", truncateUTF8(op, 64))
	}
	if q.From != nil {
		tx = tx.Where("ts >= ?", *q.From)
	}
	if q.To != nil {
		tx = tx.Where("ts <= ?", *q.To)
	}

	limit := q.Limit
	if limit <= 0 {
		limit = storage.DefaultUsageLimit
	}
	if limit > storage.MaxUsageLimit {
		limit = storage.MaxUsageLimit
	}

	var rows []storage.ChannelUsageRow
	if err := tx.Order("ts DESC, seq_id DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("usage sql query: %w", err)
	}

	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, usageRowToMap(row))
	}
	return out, nil
}

// QueryPage 基于索引分页查询 jm_channel_usage，返回当前筛选条件的精确总量（不受 MaxUsageLimit 截断）
// 以及按 ts DESC, seq_id DESC 稳定排序的当前页记录；limit 钳制到 1..storage.MaxUsageLimit，offset 钳制 >= 0。
func (d *SQLUsageDomain) QueryPage(ctx context.Context, q storage.UsageQuery, limit, offset int) ([]map[string]any, int64, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return nil, 0, &UsageWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}

	if limit <= 0 {
		limit = storage.DefaultUsageLimit
	}
	if limit > storage.MaxUsageLimit {
		limit = storage.MaxUsageLimit
	}
	if offset < 0 {
		offset = 0
	}

	baseQuery := func() *gorm.DB {
		tx := d.store.DB().WithContext(ctx).Model(&storage.ChannelUsageRow{})
		if acc := strings.TrimSpace(q.AccountID); acc != "" {
			tx = tx.Where("account_id = ?", truncateUTF8(acc, 128))
		}
		if traceID := strings.TrimSpace(q.TraceID); traceID != "" {
			tx = tx.Where("trace_id = ?", truncateUTF8(traceID, 128))
		}
		if ch := strings.TrimSpace(q.Channel); ch != "" {
			tx = tx.Where("channel = ?", truncateUTF8(ch, 32))
		}
		if op := strings.TrimSpace(q.Operation); op != "" {
			tx = tx.Where("action = ?", truncateUTF8(op, 64))
		}
		if q.From != nil {
			tx = tx.Where("ts >= ?", *q.From)
		}
		if q.To != nil {
			tx = tx.Where("ts <= ?", *q.To)
		}
		return tx
	}

	var total int64
	if err := baseQuery().Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("usage sql query page count: %w", err)
	}
	if total == 0 || int64(offset) >= total {
		return []map[string]any{}, total, nil
	}

	var rows []storage.ChannelUsageRow
	if err := baseQuery().Order("ts DESC, seq_id DESC").Offset(offset).Limit(limit).Find(&rows).Error; err != nil {
		return nil, 0, fmt.Errorf("usage sql query page: %w", err)
	}

	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, usageRowToMap(row))
	}
	return out, total, nil
}

type sqlAPIKeyUsageAggRow struct {
	APIKeyID  string  `gorm:"column:api_key_id"`
	Result    string  `gorm:"column:result"`
	CallCount int64   `gorm:"column:call_count"`
	Credits   float64 `gorm:"column:credits"`
	Quota     float64 `gorm:"column:quota"`
}

// SummarizeByAPIKey 通过索引聚合 SQL 按 api_key_id + result 统计用量（明细零全表 payload 扫描），
// 并合并日聚合行（is_aggregate = true）中的压缩计数，保证保留归档后累计口径一致。
func (d *SQLUsageDomain) SummarizeByAPIKey(ctx context.Context) (map[string]APIKeyUsageSummary, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return nil, &UsageWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	out := make(map[string]APIKeyUsageSummary)

	// 1. 明细行：纯 SQL GROUP BY 命中 idx_jm_usage_apikey_result，不扫描 payload_json。
	var detailRows []sqlAPIKeyUsageAggRow
	if err := d.store.DB().WithContext(ctx).
		Model(&storage.ChannelUsageRow{}).
		Select("api_key_id, result, COUNT(*) AS call_count, COALESCE(SUM(credits_cost), 0) AS credits, COALESCE(SUM(quota_cost), 0) AS quota").
		Where("api_key_id <> ? AND is_aggregate = ?", "", false).
		Group("api_key_id, result").
		Scan(&detailRows).Error; err != nil {
		return nil, fmt.Errorf("usage sql summarize by api key: %w", err)
	}
	for _, r := range detailRows {
		keyID := strings.TrimSpace(r.APIKeyID)
		if keyID == "" {
			continue
		}
		cur := out[keyID]
		cnt := int(r.CallCount)
		cur.TotalCalls += cnt
		switch strings.ToLower(strings.TrimSpace(r.Result)) {
		case ResultSuccess, "ok":
			cur.SuccessCalls += cnt
		case ResultFailed, "error":
			cur.FailedCalls += cnt
		}
		cur.Credits += r.Credits
		cur.Quota += r.Quota
		out[keyID] = cur
	}

	// 2. 日聚合行（体量极小）：读取 count 还原压缩前调用次数，叠加 credits/quota。
	var aggRows []storage.ChannelUsageRow
	if err := d.store.DB().WithContext(ctx).
		Select("api_key_id, result, credits_cost, quota_cost, is_aggregate, payload_json").
		Where("api_key_id <> ? AND is_aggregate = ?", "", true).
		Find(&aggRows).Error; err != nil {
		return nil, fmt.Errorf("usage sql summarize aggregates by api key: %w", err)
	}
	for _, r := range aggRows {
		keyID := strings.TrimSpace(r.APIKeyID)
		if keyID == "" {
			continue
		}
		m := usageRowToMap(r)
		cnt := extractUsageItemCount(m)
		cur := out[keyID]
		cur.TotalCalls += cnt
		switch strings.ToLower(strings.TrimSpace(r.Result)) {
		case ResultSuccess, "ok":
			cur.SuccessCalls += cnt
		case ResultFailed, "error":
			cur.FailedCalls += cnt
		}
		cur.Credits += r.CreditsCost
		cur.Quota += r.QuotaCost
		out[keyID] = cur
	}

	return out, nil
}

type sqlChannelAccountAggRow struct {
	Channel   string  `gorm:"column:channel"`
	AccountID string  `gorm:"column:account_id"`
	Result    string  `gorm:"column:result"`
	CallCount int64   `gorm:"column:call_count"`
	Credits   float64 `gorm:"column:credits"`
	Quota     float64 `gorm:"column:quota"`
}

// SummarizeByChannelAccount 通过 SQL 聚合按 channel + account_id 汇总历史与实时用量统计。
func (d *SQLUsageDomain) SummarizeByChannelAccount(ctx context.Context) (map[string]ChannelAccountUsageSummary, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return nil, &UsageWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	out := make(map[string]ChannelAccountUsageSummary)

	var detailRows []sqlChannelAccountAggRow
	if err := d.store.DB().WithContext(ctx).
		Model(&storage.ChannelUsageRow{}).
		Select("channel, account_id, result, COUNT(*) AS call_count, COALESCE(SUM(credits_cost), 0) AS credits, COALESCE(SUM(quota_cost), 0) AS quota").
		Where("channel <> ? AND account_id <> ? AND is_aggregate = ?", "", "", false).
		Group("channel, account_id, result").
		Scan(&detailRows).Error; err != nil {
		return nil, fmt.Errorf("usage sql summarize by channel account: %w", err)
	}
	for _, r := range detailRows {
		ch := strings.TrimSpace(r.Channel)
		acc := strings.TrimSpace(r.AccountID)
		if ch == "" || acc == "" {
			continue
		}
		k := ch + ":" + acc
		cur := out[k]
		cur.Channel = ch
		cur.AccountID = acc
		cnt := int(r.CallCount)
		cur.TotalCalls += cnt
		switch strings.ToLower(strings.TrimSpace(r.Result)) {
		case ResultSuccess, "ok":
			cur.SuccessCalls += cnt
		case ResultFailed, "error":
			cur.FailedCalls += cnt
		}
		cur.Credits += r.Credits
		cur.Quota += r.Quota
		out[k] = cur
	}

	var aggRows []storage.ChannelUsageRow
	if err := d.store.DB().WithContext(ctx).
		Select("channel, account_id, result, credits_cost, quota_cost, is_aggregate, payload_json").
		Where("channel <> ? AND account_id <> ? AND is_aggregate = ?", "", "", true).
		Find(&aggRows).Error; err != nil {
		return nil, fmt.Errorf("usage sql summarize aggregates by channel account: %w", err)
	}
	for _, r := range aggRows {
		ch := strings.TrimSpace(r.Channel)
		acc := strings.TrimSpace(r.AccountID)
		if ch == "" || acc == "" {
			continue
		}
		k := ch + ":" + acc
		m := usageRowToMap(r)
		cnt := extractUsageItemCount(m)
		cur := out[k]
		cur.Channel = ch
		cur.AccountID = acc
		cur.TotalCalls += cnt
		switch strings.ToLower(strings.TrimSpace(r.Result)) {
		case ResultSuccess, "ok":
			cur.SuccessCalls += cnt
		case ResultFailed, "error":
			cur.FailedCalls += cnt
		}
		cur.Credits += r.CreditsCost
		cur.Quota += r.QuotaCost
		out[k] = cur
	}

	return out, nil
}

func (d *SQLUsageDomain) checkIdemLocked(key, actorID, fp string) (*usageIdemRecord, error) {
	if key == "" {
		return nil, nil
	}
	if rec, ok := d.idem[key]; ok {
		if rec.Actor == actorID && rec.Fingerprint == fp {
			copied := rec
			return &copied, nil
		}
		return nil, &UsageIdempotencyConflictError{Key: key}
	}
	return nil, nil
}

func (d *SQLUsageDomain) storeIdemLocked(key string, rec usageIdemRecord) {
	if d.idem == nil {
		d.idem = map[string]usageIdemRecord{}
	}
	d.idem[key] = rec
	d.idemOrder = append(d.idemOrder, key)
	if len(d.idem) <= usageIdemMaxRecords {
		return
	}
	for len(d.idem) > usageIdemMaxRecords && len(d.idemOrder) > 0 {
		oldest := d.idemOrder[0]
		d.idemOrder = d.idemOrder[1:]
		delete(d.idem, oldest)
	}
}

func entryToUsageRow(entry Entry, itemMap map[string]any) (storage.ChannelUsageRow, error) {
	rawJSON, err := json.Marshal(itemMap)
	if err != nil {
		return storage.ChannelUsageRow{}, fmt.Errorf("usage: encode payload json: %w", err)
	}
	_, apiKeyID, _ := extractUsageAttribution(itemMap)
	dayKey := startOfDayUTC(entry.TS).Format("2006-01-02")
	return storage.ChannelUsageRow{
		EntryID:     truncateUTF8(entry.ID, 160),
		EntryIDHash: storage.HashKeySHA256(entry.ID),
		TS:          entry.TS,
		DayKey:      dayKey,
		Channel:     truncateUTF8(entry.Channel, 32),
		AccountID:   truncateUTF8(entry.AccountID, 128),
		APIKeyID:    truncateUTF8(apiKeyID, 128),
		Action:      truncateUTF8(entry.Action, 64),
		Result:      truncateUTF8(entry.Result, 64),
		TraceID:     truncateUTF8(entry.TraceID, 128),
		IsAggregate: entry.IsAggregate(),
		QuotaCost:   entry.Cost.Quota,
		CreditsCost: entry.Cost.Credits,
		PayloadJSON: storage.JSONText(rawJSON),
	}, nil
}

func usageRowToMap(row storage.ChannelUsageRow) map[string]any {
	if strings.TrimSpace(string(row.PayloadJSON)) != "" {
		var m map[string]any
		if err := jsonio.Unmarshal([]byte(row.PayloadJSON), &m); err == nil && m != nil {
			return m
		}
	}
	cost := map[string]any{
		"credits": compactNumber(row.CreditsCost),
		"quota":   compactNumber(row.QuotaCost),
	}
	if row.IsAggregate {
		cost["aggregated"] = true
	}
	m := map[string]any{
		"id":         row.EntryID,
		"ts":         compactNumber(row.TS),
		"trace_id":   row.TraceID,
		"channel":    row.Channel,
		"account_id": row.AccountID,
		"action":     row.Action,
		"result":     row.Result,
		"cost":       cost,
	}
	if row.IsAggregate {
		m["note"] = DailyAggregateNote
	}
	if row.APIKeyID != "" {
		m["extra"] = map[string]any{"api_key_id": row.APIKeyID}
	}
	return m
}

func readDomainGenerationInTx(tx *gorm.DB, domain string) (uint64, error) {
	var row storage.DomainMetaRow
	err := tx.Where("domain = ?", strings.ToLower(strings.TrimSpace(domain))).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return row.Generation, nil
}

// bumpDomainGenerationAtomicInTx 在事务内无 CAS 失败风险地递增 domain generation，
// 供高并发 AppendInTx 与无 expected_generation 的常规写入安全共享单调版本号。
func bumpDomainGenerationAtomicInTx(tx *gorm.DB, domain string, nowMs int64) (prev uint64, next uint64, err error) {
	key := strings.ToLower(strings.TrimSpace(domain))
	if nowMs <= 0 {
		nowMs = time.Now().UTC().UnixMilli()
	}
	seed := storage.DomainMetaRow{
		Domain:      key,
		Generation:  0,
		UpdatedAtMs: nowMs,
	}
	if err := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "domain"}},
		DoNothing: true,
	}).Create(&seed).Error; err != nil {
		return 0, 0, err
	}
	if err := tx.Model(&storage.DomainMetaRow{}).
		Where("domain = ?", key).
		Updates(map[string]any{
			"generation":    gorm.Expr("generation + 1"),
			"updated_at_ms": nowMs,
		}).Error; err != nil {
		return 0, 0, err
	}
	var updated storage.DomainMetaRow
	if err := tx.Where("domain = ?", key).First(&updated).Error; err != nil {
		return 0, 0, err
	}
	next = updated.Generation
	if next > 0 {
		prev = next - 1
	}
	return prev, next, nil
}

// truncateUTF8 按 rune 上限安全截断字符串，保证三库 VARCHAR(N) 永不触发长度溢出或截断半个 UTF-8 字符。
func truncateUTF8(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

var _ UsageRepository = (*SQLUsageDomain)(nil)

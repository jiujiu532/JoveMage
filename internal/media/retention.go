package media

import (
	"sort"
	"strings"
	"time"
)

type RetentionPlan struct {
	RetentionDays int
	Now           time.Time
	Expired       []MediaMetadata
	Kept          []MediaMetadata
}

func ComputeExpiry(createdAt string, now time.Time, retentionDays int) (expired bool, remaining *int64) {
	if retentionDays <= 0 {
		return false, nil
	}
	created, ok := parseCreatedAt(createdAt)
	if !ok {
		return false, nil
	}
	expiresAt := created.Add(time.Duration(retentionDays) * 24 * time.Hour)
	diff := expiresAt.Sub(now)
	if diff <= 0 {
		zero := int64(0)
		return true, &zero
	}
	secs := int64(diff.Seconds())
	return false, &secs
}

func ApplyExpiry(item MediaMetadata, now time.Time, retentionDays int) MediaMetadata {
	expired, remaining := ComputeExpiry(item.CreatedAt, now, retentionDays)
	item.Expired = expired
	item.ExpiresInSeconds = remaining
	return item
}

// ComputeRemoteExpiry 按远端副本首次核验通过时间（Q5 first_verified_at_s，UTC 秒）计算远端到期状态与剩余秒数。
// 当 retentionDays <= 0 或尚未核验（firstVerifiedAtS 为空/非正）时返回 (false, nil)，绝不用图片创建时间代替远端起算点。
func ComputeRemoteExpiry(firstVerifiedAtS *int64, now time.Time, retentionDays int) (expired bool, remaining *int64) {
	if retentionDays <= 0 || firstVerifiedAtS == nil || *firstVerifiedAtS <= 0 {
		return false, nil
	}
	verifiedAt := time.Unix(*firstVerifiedAtS, 0).UTC()
	expiresAt := verifiedAt.Add(time.Duration(retentionDays) * 24 * time.Hour)
	diff := expiresAt.Sub(now.UTC())
	if diff <= 0 {
		zero := int64(0)
		return true, &zero
	}
	secs := int64(diff.Seconds())
	return false, &secs
}

// ApplyReplicaExpiry 统一计算本地正式原图与远端 WebDAV 副本的独立倒计时及整图可用/过期状态：
//   - 仅本地且无远端/暂存/已过期标记的条目保持与 ApplyExpiry 完全一致的向后兼容语义；
//   - 若本地可用，计算并保留 ExpiresInSeconds；
//   - 若远端可用且配置了有限 webdavRetentionDays 且具备 FirstVerifiedAtS，计算 RemoteExpiresInSeconds；
//   - 严禁将“本地已过期但远端仍可读”或“私有暂存/未同步唯一副本受保护”的条目误标为 Expired=true；
//   - 仅当本地、暂存、远端均不可用或全部过期时，才将 Expired 置为 true。
func ApplyReplicaExpiry(
	item MediaMetadata,
	now time.Time,
	localRetentionDays int,
	webdavRetentionDays int,
	webdavAutoCleanup bool,
) MediaMetadata {
	if item.FirstVerifiedAtS != nil && *item.FirstVerifiedAtS > 0 && strings.TrimSpace(item.FirstVerifiedAt) == "" {
		item.FirstVerifiedAt = time.Unix(*item.FirstVerifiedAtS, 0).UTC().Format(time.RFC3339)
	}

	// 纯 local 兼容路径：与既有 ApplyExpiry 语义 100% 一致（正在进行 Q1 手动历史同步的 pending_sync 除外）。
	if (item.Storage == "" || item.Storage == "local") &&
		item.Local && !item.WebDAV && !item.StagingAvailable &&
		!item.LocalExpired && !item.RemoteExpired &&
		item.ReplicaStatus != ReplicaStatusPendingSync {
		item.RemoteExpiresInSeconds = nil
		return ApplyExpiry(item, now, localRetentionDays)
	}

	var (
		localExp    bool
		localUsable bool
	)
	if item.Local && !item.LocalExpired {
		var localRem *int64
		localExp, localRem = ComputeExpiry(item.CreatedAt, now, localRetentionDays)
		item.ExpiresInSeconds = localRem
		// Q4 / N-5 保护：both 模式尚未可靠同步的唯一正式本地副本，或正在进行 Q1 手动历史同步
		// （ReplicaStatus == pending_sync）而受保护可读的本地正式原图，不会被保留清理删除，保持可读且 Expired=false。
		if !item.WebDAV && !item.RemoteExpired && (item.Storage == "both" || item.ReplicaStatus == ReplicaStatusPendingSync) {
			localUsable = true
		} else {
			localUsable = !localExp
		}
	} else {
		item.ExpiresInSeconds = nil
		localUsable = false
	}

	stagingUsable := item.StagingAvailable

	var (
		remoteExp    bool
		remoteUsable bool
	)
	if item.WebDAV && !item.RemoteExpired {
		var remoteRem *int64
		remoteExp, remoteRem = ComputeRemoteExpiry(item.FirstVerifiedAtS, now, webdavRetentionDays)
		item.RemoteExpiresInSeconds = remoteRem
		remoteUsable = !(webdavAutoCleanup && remoteExp)
	} else {
		item.RemoteExpiresInSeconds = nil
		remoteUsable = false
	}

	if localUsable || stagingUsable || remoteUsable {
		item.Expired = false
		return item
	}

	// 无可用副本：当已标记过期、达到过期门槛或 replica_status=expired 时标记整图 Expired=true。
	if item.LocalExpired || item.RemoteExpired || item.ReplicaStatus == ReplicaStatusExpired || localExp || (webdavAutoCleanup && remoteExp) {
		item.Expired = true
		return item
	}
	if localRetentionDays > 0 {
		exp, _ := ComputeExpiry(item.CreatedAt, now, localRetentionDays)
		item.Expired = exp
		return item
	}
	item.Expired = false
	return item
}

func PlanRetention(items []MediaMetadata, now time.Time, retentionDays int) RetentionPlan {
	plan := RetentionPlan{RetentionDays: retentionDays, Now: now}
	for _, item := range items {
		updated := ApplyExpiry(item, now, retentionDays)
		if updated.Expired {
			plan.Expired = append(plan.Expired, updated)
		} else {
			plan.Kept = append(plan.Kept, updated)
		}
	}
	sort.SliceStable(plan.Expired, func(i, j int) bool {
		return plan.Expired[i].CreatedAt < plan.Expired[j].CreatedAt
	})
	return plan
}

type CleanupTargetPlan struct {
	TargetFreeBytes int64
	CurrentFree     int64
	Candidates      []MediaMetadata
	Removed         int
	FreedBytes      int64
	Done            bool
	DryRun          bool
}

func PlanCleanupToTarget(items []MediaMetadata, currentFree, targetFree int64, dryRun bool) CleanupTargetPlan {
	plan := CleanupTargetPlan{
		TargetFreeBytes: targetFree,
		CurrentFree:     currentFree,
		DryRun:          dryRun,
		Done:            currentFree >= targetFree,
	}
	if plan.Done {
		return plan
	}
	sorted := append([]MediaMetadata{}, items...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].CreatedAt == sorted[j].CreatedAt {
			return sorted[i].Rel < sorted[j].Rel
		}
		return sorted[i].CreatedAt < sorted[j].CreatedAt
	})
	need := targetFree - currentFree
	var freed int64
	for _, item := range sorted {
		if freed >= need {
			break
		}
		plan.Candidates = append(plan.Candidates, item)
		freed += item.Size
		plan.Removed++
	}
	plan.FreedBytes = freed
	plan.Done = currentFree+freed >= targetFree
	return plan
}

func parseCreatedAt(value string) (time.Time, bool) {
	text := strings.TrimSpace(value)
	if text == "" {
		return time.Time{}, false
	}
	layouts := []string{
		"2006-01-02 15:04:05",
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if parsed, err := time.ParseInLocation(layout, text, beijing); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

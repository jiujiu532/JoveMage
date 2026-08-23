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

package lifecycle

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestJobsDefaultIsEmpty(t *testing.T) {
	if jobs := Jobs(Hooks{}, Schedule{}); len(jobs) != 0 {
		t.Fatalf("Jobs() = %v, want no jobs", jobs)
	}
}

func TestJobsStableMappingAndOrder(t *testing.T) {
	hook := func(context.Context, time.Time) error { return nil }
	jobs := Jobs(Hooks{
		AccountWatcher: hook,
		QuotaRefresh:   hook,
		Cleanup:        hook,
		Retention:      hook,
		Backup:         hook,
	}, Schedule{
		AccountWatcherInterval: time.Minute,
		QuotaRefreshInterval:   2 * time.Minute,
		CleanupInterval:        3 * time.Minute,
		RetentionInterval:      4 * time.Minute,
		BackupInterval:         5 * time.Minute,
	})
	got := make([]string, 0, len(jobs))
	for _, job := range jobs {
		got = append(got, job.Name)
		if job.Interval <= 0 || job.RunOnStart {
			t.Fatalf("job %#v has unexpected schedule", job)
		}
	}
	want := []string{"account-watcher", "quota-refresh", "cleanup", "retention", "backup"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("job names = %v, want %v", got, want)
	}
}

func TestJobsRunOnStartRegistersZeroIntervalHook(t *testing.T) {
	hook := func(context.Context, time.Time) error { return nil }
	jobs := Jobs(Hooks{Retention: hook}, Schedule{RunOnStart: true})
	if len(jobs) != 1 {
		t.Fatalf("job count = %d, want 1", len(jobs))
	}
	if jobs[0].Name != "retention" || jobs[0].Interval != 0 || !jobs[0].RunOnStart {
		t.Fatalf("job = %#v, want retention startup-only hook", jobs[0])
	}
}

func TestJobsSkipsNilAndUnscheduledHooks(t *testing.T) {
	hook := func(context.Context, time.Time) error { return nil }
	jobs := Jobs(Hooks{QuotaRefresh: hook, Cleanup: nil}, Schedule{})
	if len(jobs) != 0 {
		t.Fatalf("job count = %d, want 0", len(jobs))
	}
}

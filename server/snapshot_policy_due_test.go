package main

import (
	"testing"
	"time"

	"kvm-center/internal/models"
)

// A tick comes a few microseconds earlier or later than a minute after the
// one before. That must not cost the policy a whole minute.
func TestSnapshotPolicyKeepsItsInterval(t *testing.T) {
	last := time.Date(2026, 3, 1, 3, 0, 0, 0, time.UTC)
	for _, minutes := range []int{1, 60, 1440} {
		p := &models.SnapshotPolicy{EveryMinutes: minutes, LastRunAt: last}
		next := last.Add(time.Duration(minutes) * time.Minute)
		for now, want := range map[time.Time]bool{
			next.Add(-snapshotSchedulerTick):               false,
			next.Add(-snapshotSchedulerTick + time.Second): false,
			next.Add(-20 * time.Microsecond):               true,
			next.Add(20 * time.Microsecond):                true,
		} {
			if due := policyIsDue(p, now); due != want {
				t.Errorf("every %d minutes, %s after the last run: due is %v", minutes, now.Sub(last), due)
			}
		}
	}
	if !policyIsDue(&models.SnapshotPolicy{EveryMinutes: 1440}, last) {
		t.Error("a new policy does not run at once")
	}
}

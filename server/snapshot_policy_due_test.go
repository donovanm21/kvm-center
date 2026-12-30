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

// 200,000,000 minutes overflow time.Duration, and the policy would be due every minute.
func TestPolicyIntervalHasALimit(t *testing.T) {
	s := newTestStore(t)
	for minutes, ok := range map[int]bool{0: false, 1: true, maxPolicyMinutes: true, maxPolicyMinutes + 1: false, 200_000_000: false} {
		p := &models.SnapshotPolicy{Name: "rare", EveryMinutes: minutes}
		if err := s.CreateSnapshotPolicy(p); (err == nil) != ok {
			t.Errorf("%d minutes: %v", minutes, err)
		} else if ok && policyIsDue(&models.SnapshotPolicy{EveryMinutes: minutes, LastRunAt: time.Now()}, time.Now()) {
			t.Errorf("%d minutes: due at once", minutes)
		}
	}
	p := &models.SnapshotPolicy{Name: "changed", EveryMinutes: 60}
	if err := s.CreateSnapshotPolicy(p); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSnapshotPolicy(p.ID, func(p *models.SnapshotPolicy) error { p.EveryMinutes = 200_000_000; return nil }); err == nil {
		t.Error("a change to 200,000,000 minutes was accepted")
	}
}

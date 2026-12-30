package main

import (
	"testing"
	"time"
)

func TestLiveMetricsRetryWait(t *testing.T) {
	var wait time.Duration
	for i, step := range []struct{ lasted, want time.Duration }{
		{0, 2 * time.Second},
		{0, 4 * time.Second},
		{3 * time.Second, 8 * time.Second},
		{0, 16 * time.Second},
		{0, 32 * time.Second},
		{0, 32 * time.Second},
		{time.Hour, 2 * time.Second}, // the server was back, and is restarted again
		{0, 4 * time.Second},
	} {
		if wait = liveMetricsRetryWait(wait, step.lasted); wait != step.want {
			t.Errorf("attempt %d after a stream of %s: wait %s, want %s", i, step.lasted, wait, step.want)
		}
	}
}

package main

// lifecycle.go (v5.29.0): watches VM power-state changes and triggers
// an immediate telemetry POST when anything flips. Complements the
// 15 s HTTP tick + the 3 s gRPC metrics stream:
//
//   - HTTP telemetry (15 s): authoritative inventory
//   - gRPC live metrics (3 s): numeric gauges (CPU/mem)
//   - lifecycle watcher (2 s): state flips → immediate full telemetry
//
// Without this, a VM that goes running → shut off wouldn't reflect in
// the UI for up to 15 s. Each poll is one command for all VMs.

import (
	"context"
	"log"
	"maps"
	"time"
)

const lifecyclePollInterval = 2 * time.Second

// startLifecycleWatcher fires sendTelemetry immediately when any VM's
// state changes between polls. Runs until ctx is cancelled.
func startLifecycleWatcher(ctx context.Context, serverURL string, agentPort int) {
	prev, _ := snapshotVMStates()
	ticker := time.NewTicker(lifecyclePollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cur, err := snapshotVMStates()
			if err == nil && !maps.Equal(prev, cur) {
				log.Printf("lifecycle: VM state change detected — firing immediate telemetry")
				sendTelemetry(serverURL, agentPort)
				prev = cur
			}
		}
	}
}

// snapshotVMStates returns the state of every VM, as the number that libvirt
// uses for it.
func snapshotVMStates() (map[string]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), virshTimeout)
	defer cancel()
	stats, err := domStats(ctx, "--state")
	if err != nil {
		return nil, err
	}
	states := make(map[string]string, len(stats))
	for name, vm := range stats {
		states[name] = vm["state.state"]
	}
	return states, nil
}

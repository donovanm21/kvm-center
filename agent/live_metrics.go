package main

// live_metrics.go (v5.28.0): streams per-running-VM CPU/mem samples
// to the control plane over gRPC every few seconds. Complements the
// 15 s HTTP telemetry tick — the HTTP path remains authoritative for
// inventory/state changes; gRPC just keeps the numeric gauges fresh
// without hammering telemetry cadence (which also updates hosts,
// storage, hardware, etc).
//
// Connection policy: one persistent client stream, re-opened on
// failure. If the server is unreachable we back off and keep the
// 15 s telemetry path covering state.

import (
	"context"
	"crypto/tls"
	"log"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"

	agentpb "kvm-center/gen/agentpb"
)

const liveMetricsInterval = 3 * time.Second

// startLiveMetricsStreamer opens a gRPC client stream to serverURL and
// pushes per-running-VM CPU/mem samples every liveMetricsInterval.
// Runs until ctx is cancelled. Non-fatal stream errors trigger a
// reconnect with backoff.
func startLiveMetricsStreamer(ctx context.Context, serverURL string) {
	grpcAddr := deriveGRPCAddr(serverURL)
	if grpcAddr == "" {
		log.Printf("live-metrics: no grpc address derivable from %q — streamer disabled", serverURL)
		return
	}
	hostID := hostname()
	var wait time.Duration
	for ctx.Err() == nil {
		started := time.Now()
		err := runOneLiveMetricsStream(ctx, grpcAddr, hostID)
		if err == nil {
			continue
		}
		wait = liveMetricsRetryWait(wait, time.Since(started))
		log.Printf("live-metrics: stream ended (%v) — reconnecting in %s", err, wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// liveMetricsRetryWait doubles the time between attempts from 2 to 32 seconds.
// It begins anew after a stream that worked for a while.
func liveMetricsRetryWait(previous, streamLasted time.Duration) time.Duration {
	if previous == 0 || streamLasted >= time.Minute {
		return 2 * time.Second
	}
	return min(2*previous, 32*time.Second)
}

func runOneLiveMetricsStream(ctx context.Context, grpcAddr, hostID string) error {
	// Server multiplexes gRPC on its TLS port (:8190). Use the shared
	// trust config so KVM_CENTER_AGENT_VERIFY_TLS / KVM_CENTER_SERVER_CA
	// apply uniformly across HTTP + gRPC.
	tlsCfg := agentServerTLSConfig()
	if leaf, ok := agentClientCert(); ok {
		tlsCfg.Certificates = []tls.Certificate{leaf}
	}
	creds := credentials.NewTLS(tlsCfg)
	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(creds))
	if err != nil {
		return err
	}
	// Defer every cleanup immediately after the corresponding resource
	// is acquired. Belt-and-braces: conn.Close() tears down any open
	// stream, but keeping a dedicated stream close makes the cleanup
	// invariant obvious and guards against a future edit that moves
	// the defers around. (P0.3, v5.36.)
	defer conn.Close()
	client := agentpb.NewAgentServiceClient(conn)
	// Identify ourselves to the gRPC auth interceptor — Tier 2 #9.
	streamCtx := metadata.AppendToOutgoingContext(ctx, "x-kvmc-agent-host", hostID)
	stream, err := client.StreamVMMetrics(streamCtx)
	if err != nil {
		return err
	}
	defer func() { _, _ = stream.CloseAndRecv() }()
	ticker := time.NewTicker(liveMetricsInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := sendLiveMetricsFrame(stream, hostID); err != nil {
				return err
			}
		}
	}
}

func sendLiveMetricsFrame(stream agentpb.AgentService_StreamVMMetricsClient, hostID string) error {
	for _, sample := range liveSamples(hostID) {
		if err := stream.Send(sample); err != nil {
			return err
		}
	}
	return nil
}

// virsh domstats labels readings only by name. Check the running identities
// on both sides of the read, in one process with one shared timeout.
const livePoll = "list --uuid --name; echo STATS; domstats --list-running --cpu-total --balloon --nowait; echo AFTER; list --uuid --name"

func liveIDs(list string) map[string]string {
	ids := make(map[string]string)
	for _, line := range strings.Split(list, "\n") {
		id, name, ok := strings.Cut(line, " ")
		if !ok || !commandUUIDPattern.MatchString(id) {
			continue
		}
		if _, duplicate := ids[name]; duplicate {
			id = ""
		}
		ids[name] = id
	}
	return ids
}

// liveSamples reads the CPU and memory use of all running VMs with one
// command. What does not change so fast comes from the last full report; a VM
// that is not in it yet follows with the next one.
func liveSamples(hostID string) []*agentpb.VMMetricSample {
	known := lastVMs.Load()
	if known == nil || hangingBefore.Load() >= maxHanging {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), virshTimeout)
	defer cancel()
	// --nowait: a VM that is busy, as during a migration, must not hold up the others.
	out, err := virshRead(ctx, livePoll)
	if err != nil {
		return nil // the report by HTTP says that libvirt does not answer
	}
	first, rest, ok := strings.Cut(string(out), "\nSTATS\n")
	if !ok {
		return nil
	}
	readings, last, ok := strings.Cut(rest, "\nAFTER\n")
	if !ok {
		return nil
	}
	before, after := liveIDs(first), liveIDs(last)
	stats := parseDomStats(readings)
	now := time.Now().Unix()
	var samples []*agentpb.VMMetricSample
	for _, vm := range *known {
		values, running := stats[vm.Name]
		if !running || vm.UUID == "" || before[vm.Name] != vm.UUID || after[vm.Name] != vm.UUID {
			continue
		}
		balloon := make(map[string]uint64)
		for ours, theirs := range map[string]string{"actual": "current", "available": "available", "unused": "unused",
			"disk_caches": "disk_caches", "last_update": "last-update"} {
			if n, err := strconv.ParseUint(values["balloon."+theirs], 10, 64); err == nil {
				balloon[ours] = n
			}
		}
		used, ok := balloonUsedMB(balloon)
		if !ok {
			used = vm.MemUsageMB
		}
		samples = append(samples, &agentpb.VMMetricSample{
			VmUuid:     vm.UUID,
			HostId:     hostID,
			CpuUsage:   cpuPercent(vm.UUID, values["cpu.time"], vm.CPUCount),
			MemUsageMb: int64(used),
			ReportedAt: now,
		})
	}
	return samples
}

// deriveGRPCAddr picks the host:port the agent should dial for gRPC.
// Explicit override via KVM_CENTER_GRPC_ADDR wins. Otherwise: the
// server multiplexes gRPC on its TLS port (:8190) regardless of
// whether the agent's HTTP telemetry goes to :8090 (plain) or :8190
// (TLS). We strip scheme+path from serverURL and rewrite the port
// to the multiplex port.
func deriveGRPCAddr(serverURL string) string {
	if v := os.Getenv("KVM_CENTER_GRPC_ADDR"); v != "" {
		return v
	}
	if serverURL == "" {
		return ""
	}
	u, err := url.Parse(serverURL)
	host := ""
	if err == nil && u.Host != "" {
		host = u.Host
	} else {
		s := strings.TrimPrefix(serverURL, "https://")
		s = strings.TrimPrefix(s, "http://")
		host = strings.TrimRight(s, "/")
	}
	// Strip whatever port the HTTP telemetry URL carries and pin to the
	// multiplex port. host:port → host; bare host stays bare.
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return net.JoinHostPort(strings.Trim(host, "[]"), "8190")
}

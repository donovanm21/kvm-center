package main

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http/httptest"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	agentpb "kvm-center/gen/agentpb"
	"kvm-center/internal/models"
)

// newGRPCIdentity serves the agent RPCs the way production does, through the
// HTTPS server and its client-certificate policy, for two hosts with a VM each.
func newGRPCIdentity(t *testing.T, requireCert bool) (*identityHarness, func(cert *tls.Certificate, header string) (agentpb.AgentServiceClient, context.Context)) {
	t.Helper()
	h := &identityHarness{t: t, s: newTestStore(t), ca: newTestCA(t)}
	f := h.s.GetFeatures()
	f.GRPCRequireClientCert = requireCert
	h.s.SetFeatures(f)
	for _, id := range []string{"hv01", "hv02"} {
		h.s.ApplyTelemetry(&models.TelemetryPayload{HostID: id, VMs: []models.VM{{UUID: "vm-" + id, Name: "vm-" + id, State: models.VMRunning}}})
	}
	srv := httptest.NewUnstartedServer(buildGRPCServer(h.s))
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{ClientCAs: h.ca.Pool(), ClientAuth: tls.VerifyClientCertIfGiven}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return h, func(cert *tls.Certificate, header string) (agentpb.AgentServiceClient, context.Context) {
		cfg := &tls.Config{InsecureSkipVerify: true}
		if cert != nil {
			cfg.Certificates = []tls.Certificate{*cert}
		}
		conn, err := grpc.NewClient(srv.Listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		ctx, cancel := context.WithTimeout(authedGRPCContext(context.Background(), header), 5*time.Second)
		t.Cleanup(cancel)
		return agentpb.NewAgentServiceClient(conn), ctx
	}
}

func sendMetric(t *testing.T, c agentpb.AgentServiceClient, ctx context.Context, host string, cpu float64) (*agentpb.Ack, error) {
	t.Helper()
	stream, err := c.StreamVMMetrics(ctx)
	if err != nil {
		return nil, err
	}
	if err := stream.Send(&agentpb.VMMetricSample{HostId: host, VmUuid: "vm-" + host, CpuUsage: cpu}); err != nil && err != io.EOF {
		return nil, err
	}
	return stream.CloseAndRecv()
}

func vmCPU(t *testing.T, s *Store, host string) float64 {
	t.Helper()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, v := range s.vms[host] {
		return v.CPUUsage
	}
	t.Fatalf("no VM on %s", host)
	return 0
}

func TestGRPC_OnlyCurrentCertificateCounts(t *testing.T) {
	for _, requireCert := range []bool{true, false} {
		h, dial := newGRPCIdentity(t, requireCert)
		first := h.enrol("hv01")
		c, ctx := dial(first, "hv01")
		if _, err := sendMetric(t, c, ctx, "hv01", 11); err != nil || vmCPU(t, h.s, "hv01") != 11 {
			t.Fatalf("current certificate: %v, cpu %v", err, vmCPU(t, h.s, "hv01"))
		}

		second := h.enrol("hv01") // re-enrolment replaces the first certificate
		c, ctx = dial(first, "hv01")
		if _, err := sendMetric(t, c, ctx, "hv01", 22); status.Code(err) != codes.PermissionDenied {
			t.Errorf("requireCert=%v: superseded certificate: %v", requireCert, err)
		}
		if err := h.s.revokeHypervisorCert("hv01", "test", "lost"); err != nil {
			t.Fatal(err)
		}
		c, ctx = dial(second, "hv01")
		if _, err := sendMetric(t, c, ctx, "hv01", 33); status.Code(err) != codes.PermissionDenied {
			t.Errorf("requireCert=%v: revoked certificate: %v", requireCert, err)
		}
		if got := vmCPU(t, h.s, "hv01"); got != 11 {
			t.Errorf("requireCert=%v: refused stream changed cpu to %v", requireCert, got)
		}
	}
}

func TestGRPC_RevocationEndsOpenStream(t *testing.T) {
	h, dial := newGRPCIdentity(t, true)
	c, ctx := dial(h.enrol("hv01"), "hv01")
	stream, err := c.StreamVMMetrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&agentpb.VMMetricSample{HostId: "hv01", VmUuid: "vm-hv01", CpuUsage: 11}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); vmCPU(t, h.s, "hv01") != 11; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("first sample never arrived")
		}
	}
	if err := h.s.revokeHypervisorCert("hv01", "test", "lost"); err != nil {
		t.Fatal(err)
	}
	_ = stream.Send(&agentpb.VMMetricSample{HostId: "hv01", VmUuid: "vm-hv01", CpuUsage: 22})
	if _, err := stream.CloseAndRecv(); status.Code(err) != codes.PermissionDenied {
		t.Errorf("open stream after revocation: %v", err)
	}
	if got := vmCPU(t, h.s, "hv01"); got != 11 {
		t.Errorf("sample accepted after revocation: cpu %v", got)
	}
}

func TestGRPC_MetricsStayOnOwnHost(t *testing.T) {
	h, dial := newGRPCIdentity(t, true)
	c, ctx := dial(h.enrol("hv01"), "hv01")
	ack, err := sendMetric(t, c, ctx, "hv02", 99)
	if err != nil || ack.GetLastError() == "" {
		t.Errorf("ack %v, %v; want the refusal reported", ack, err)
	}
	if got := vmCPU(t, h.s, "hv02"); got != 0 {
		t.Errorf("hv01 set hv02's cpu to %v", got)
	}
}

// Naming a host in the metadata is enough for older agents to report, but a
// host that has shown its certificate can't be impersonated that way.
func TestGRPC_HeaderOnlyCaller(t *testing.T) {
	h, dial := newGRPCIdentity(t, false)
	c, ctx := dial(nil, "hv02")
	if _, err := sendMetric(t, c, ctx, "hv02", 5); err != nil || vmCPU(t, h.s, "hv02") != 5 {
		t.Fatalf("older agent: %v, cpu %v", err, vmCPU(t, h.s, "hv02"))
	}
	if _, err := c.OpenConsoleSession(ctx, &agentpb.ConsoleRequest{HostId: "hv02", VmName: "vm-hv02"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("console token for a caller without a certificate: %v", err)
	}

	h.enrol("hv01")
	if _, err := h.s.admitTelemetry(&models.TelemetryPayload{HostID: "hv01"}, "hv01"); err != nil {
		t.Fatal(err)
	}
	c, ctx = dial(nil, "hv01")
	if _, err := sendMetric(t, c, ctx, "hv01", 77); status.Code(err) != codes.PermissionDenied {
		t.Errorf("impersonating a certified host: %v", err)
	}

	if err := h.s.revokeHypervisorCert("hv01", "test", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := sendMetric(t, c, ctx, "hv01", 78); status.Code(err) != codes.PermissionDenied {
		t.Errorf("a revoked host without its certificate: %v", err)
	}
}

func TestGRPC_ConsoleSessionOnlyForOwnHost(t *testing.T) {
	h, dial := newGRPCIdentity(t, true)
	c, ctx := dial(h.enrol("hv01"), "hv01")
	if r, err := c.OpenConsoleSession(ctx, &agentpb.ConsoleRequest{HostId: "hv01", VmName: "vm-hv01"}); err != nil || r.GetToken() == "" {
		t.Errorf("own host: %v", err)
	}
	if _, err := c.OpenConsoleSession(ctx, &agentpb.ConsoleRequest{HostId: "hv02", VmName: "vm-hv02"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("another host: %v", err)
	}
}

// Without TLS there is no certificate to check, and nothing may panic.
func TestGRPC_ConsoleSessionNeedsTLS(t *testing.T) {
	s := newTestStore(t)
	disableMTLSDefault(s)
	s.ApplyTelemetry(&models.TelemetryPayload{HostID: "hv01"})
	addr := freeLoopbackAddr(t)
	stop, err := startGRPCServer(addr, s, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(authedGRPCContext(context.Background(), "hv01"), 5*time.Second)
	defer cancel()
	if _, err := agentpb.NewAgentServiceClient(conn).OpenConsoleSession(ctx, &agentpb.ConsoleRequest{HostId: "hv01", VmName: "vm"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("console token over plain gRPC: %v", err)
	}
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	return lis.Addr().String()
}

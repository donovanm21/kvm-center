package main

// gRPC agent service (v5.27). Foundation cut of the hybrid-transport
// roadmap item: HTTP REST stays authoritative for telemetry + setup
// + SPA + kvmctl; gRPC is used only where streaming delivers real
// value the 30 s telemetry tick can't match.
//
// Wired in v5.27:
//   - StreamMigrationProgress: agent pushes progress frames during
//     `virsh migrate`; server updates MigrationRecord in real time
//     instead of waiting for the synchronous HTTP response.
//
// Stubbed for later (return Unimplemented):
//   - StreamVMMetrics (live per-VM CPU/mem while detail page open)
//   - OpenConsoleSession (HMAC token exchange + WS URL)
//
// The gRPC listener binds to KVM_CENTER_GRPC_ADDR (default :8095)
// behind the same TLS cert as the HTTPS endpoint. Port is separate
// from HTTP/2 multiplex for simpler ops + easier firewall rules.

import (
	"context"
	"io"
	"log"
	"net"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	agentpb "kvm-center/gen/agentpb"
	"kvm-center/internal/models"
)

// agentGRPCServer implements agentpb.AgentServiceServer. Holds a
// reference to the Store so inbound stream frames can update
// MigrationRecord state in real time.
type agentGRPCServer struct {
	agentpb.UnimplementedAgentServiceServer
	store *Store
}

// StreamMigrationProgress: agent opens one stream per migration and
// pushes frames as `virsh migrate` reports progress. Server persists
// each frame into the MigrationRecord. The stream ends when the
// agent closes it (on completion, failure, or cancellation); server
// replies with a summary Ack.
//
// The caller is identified by authenticateAgent and must be the source or the
// destination of the migration it reports on.
func (s *agentGRPCServer) StreamMigrationProgress(stream agentpb.AgentService_StreamMigrationProgressServer) error {
	var frames int32
	var lastErr string
	callerHostID := agentCallerFrom(stream.Context()).hostID
	for {
		frame, err := stream.Recv()
		if err == io.EOF {
			return stream.SendAndClose(&agentpb.Ack{
				FramesAccepted: frames,
				LastError:      lastErr,
			})
		}
		if err != nil {
			return err
		}
		frames++
		if err := s.applyProgressFrame(frame, callerHostID); err != nil {
			lastErr = err.Error()
			log.Printf("grpc: migration progress frame apply failed: %v", err)
		}
	}
}

// applyProgressFrame updates the matching MigrationRecord with the
// phase + progress the agent is reporting. If a record is missing
// (e.g. the server was restarted after the migration started and
// hasn't rehydrated yet), the frame is logged and dropped — the
// agent's subsequent sync HTTP response + the boot reconciler
// cover that recovery path.
func (s *agentGRPCServer) applyProgressFrame(f *agentpb.MigrationProgress, callerHostID string) error {
	if f.GetMigrationId() == "" {
		return status.Error(codes.InvalidArgument, "migration_id required")
	}
	// Find the record by ID. MigrationRecord store is small (usually
	// <100 entries), linear scan is fine.
	var rec *models.MigrationRecord
	for _, m := range s.store.GetMigrations() {
		if m != nil && m.ID == f.GetMigrationId() {
			rec = m
			break
		}
	}
	if rec == nil {
		log.Printf("grpc: migration progress frame for unknown id=%q — agent ahead of server state, dropping",
			f.GetMigrationId())
		return nil
	}
	// Ownership check: the streaming agent must be one of the two
	// hosts party to this migration. Stops a spoofed/compromised
	// peer from poisoning another host's migration record.
	if callerHostID != "" && callerHostID != rec.SourceHost && callerHostID != rec.DestHost {
		log.Printf("grpc: refusing migration progress frame: caller host=%q is not source=%q or dest=%q for migration=%q",
			callerHostID, rec.SourceHost, rec.DestHost, rec.ID)
		return status.Error(codes.PermissionDenied, "caller is not a party to this migration")
	}
	// Terminal phases update the final status; intermediate phases
	// only bump progress/phase fields.
	phase := strings.ToLower(strings.TrimSpace(f.GetPhase()))
	switch phase {
	case "complete":
		finalizeMigration(s.store, rec, "complete", f.GetDetail())
	case "failed":
		detail := f.GetError()
		if detail == "" {
			detail = f.GetDetail()
		}
		finalizeMigration(s.store, rec, "failed", detail)
	default:
		rec.Phase = phase
		if p := f.GetProgressPct(); p > 0 {
			rec.Progress = int(p)
		}
		if d := f.GetDetail(); d != "" {
			rec.Detail = d
		}
		s.store.AddMigration(rec)
		// v5.28: fan out via SSE so open browser sessions see the
		// progress bar move without waiting for their next poll.
		if s.store.hub != nil {
			s.store.hub.Publish(EventMigration, map[string]any{
				"id":       rec.ID,
				"phase":    rec.Phase,
				"progress": rec.Progress,
				"status":   rec.Status,
			})
		}
		return nil
	}
	// Terminal finalize path already publishes via AddMigration's SSE hook.
	return nil
}

// StreamVMMetrics (v5.28.0): agent streams per-VM CPU + memory samples
// at a faster cadence than the 15 s telemetry tick. Server updates
// VM.CPUUsage / VM.MemUsageMB and fans out an `inventory` SSE event
// so the SPA's query cache invalidates and shows live numbers.
// Stream is unidirectional client→server; the agent never waits on
// an ack other than the final Ack on Close.
func (s *agentGRPCServer) StreamVMMetrics(stream agentpb.AgentService_StreamVMMetricsServer) error {
	var frames int32
	var lastErr string
	var lastPublish time.Time
	const publishDebounce = 2 * time.Second
	callerHostID := agentCallerFrom(stream.Context()).hostID
	for {
		sample, err := stream.Recv()
		if err == io.EOF {
			return stream.SendAndClose(&agentpb.Ack{FramesAccepted: frames, LastError: lastErr})
		}
		if err != nil {
			return err
		}
		frames++
		if sample.GetVmUuid() == "" {
			continue
		}
		if !sameAgentHost(callerHostID, sample.GetHostId()) {
			lastErr = "sample is for another host"
			continue
		}
		s.store.ApplyVMMetricSample(sample.GetHostId(), sample.GetVmUuid(),
			sample.GetCpuUsage(), sample.GetMemUsageMb())
		// Debounce SSE fanout — one inventory event per ~2 s is
		// plenty for the SPA's live sparklines; flooding hundreds
		// of ['vms'] invalidations per minute would thrash React
		// Query.
		if s.store.hub != nil && time.Since(lastPublish) >= publishDebounce {
			s.store.hub.Publish(EventInventory, map[string]any{"host_id": sample.GetHostId()})
			lastPublish = time.Now()
		}
	}
}

// buildGRPCServer constructs the *grpc.Server with AgentService
// registered. Keeps the registration in one place so both the
// multiplexed-on-8190 path and the optional dedicated-port path
// expose the same handlers.
//
// Every RPC goes through authenticateAgent first.
func buildGRPCServer(store *Store) *grpc.Server {
	srv := grpc.NewServer(
		grpc.StreamInterceptor(agentAuthStreamInterceptor(store)),
		grpc.UnaryInterceptor(agentAuthUnaryInterceptor(store)),
	)
	agentpb.RegisterAgentServiceServer(srv, &agentGRPCServer{store: store})
	return srv
}

// agentCaller is who an RPC comes from. certified means the host proved it
// with its current enrolment certificate instead of only naming itself.
type agentCaller struct {
	hostID    string
	certified bool
}

// authenticateAgent identifies the host behind an RPC, or refuses it.
//
// A client certificate always decides. It must be the one on record for its
// host, so revoked and replaced certificates are refused, and never fall back
// to the header. A caller without one may name a known host in the
// `x-kvmc-agent-host` metadata, for agents that predate certificates, unless
// GRPCRequireClientCert is on or that host is known to have a certificate.
func (s *Store) authenticateAgent(ctx context.Context, method string) (agentCaller, error) {
	refuse := func(code codes.Code, reason string) (agentCaller, error) {
		log.Printf("grpc: refusing %s: %s", method, reason)
		return agentCaller{}, status.Error(code, reason)
	}
	if p, ok := peer.FromContext(ctx); ok {
		if info, ok := p.AuthInfo.(credentials.TLSInfo); ok && len(info.State.VerifiedChains) > 0 {
			hostID := s.certifiedTLSHost(&info.State)
			if hostID == "" {
				return refuse(codes.PermissionDenied, "client certificate is revoked, replaced or not on record; re-enrol this host")
			}
			if s.GetHost(hostID) == nil {
				return refuse(codes.PermissionDenied, "unknown host")
			}
			return agentCaller{hostID, true}, nil
		}
	}
	if s.GetFeatures().GRPCRequireClientCert {
		return refuse(codes.Unauthenticated, "client cert required")
	}
	md, _ := metadata.FromIncomingContext(ctx)
	hostIDs := md.Get("x-kvmc-agent-host")
	if len(hostIDs) == 0 || strings.TrimSpace(hostIDs[0]) == "" {
		return refuse(codes.Unauthenticated, "x-kvmc-agent-host required")
	}
	hostID := strings.TrimSpace(hostIDs[0])
	if s.GetHost(hostID) == nil {
		return refuse(codes.PermissionDenied, "unknown host")
	}
	if s.hostRevoked(hostID) {
		return refuse(codes.PermissionDenied, errRevokedHost.Error())
	}
	if s.reportsWithCertificate(hostID) {
		return refuse(codes.PermissionDenied, "this host has an enrolment certificate; a call without it is refused")
	}
	return agentCaller{hostID, false}, nil
}

func agentCallerFrom(ctx context.Context) agentCaller {
	caller, _ := ctx.Value(agentCallerKey{}).(agentCaller)
	return caller
}

func agentAuthUnaryInterceptor(store *Store) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if !store.work.begin() {
			return nil, status.Error(codes.Unavailable, "server draining")
		}
		defer store.work.end()
		if store.shutdown != nil && store.shutdown.draining.Load() {
			return nil, status.Error(codes.Unavailable, "server draining")
		}
		caller, err := store.authenticateAgent(ctx, info.FullMethod)
		if err != nil {
			return nil, err
		}
		return handler(context.WithValue(ctx, agentCallerKey{}, caller), req)
	}
}

func agentAuthStreamInterceptor(store *Store) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if !store.work.begin() {
			return status.Error(codes.Unavailable, "server draining")
		}
		defer store.work.end()
		if store.shutdown != nil && store.shutdown.draining.Load() {
			return status.Error(codes.Unavailable, "server draining")
		}
		caller, err := store.authenticateAgent(ss.Context(), info.FullMethod)
		if err != nil {
			return err
		}
		return handler(srv, &authedServerStream{
			ServerStream: ss,
			ctx:          context.WithValue(ss.Context(), agentCallerKey{}, caller),
			recheck: func() error {
				_, err := store.authenticateAgent(ss.Context(), info.FullMethod)
				return err
			},
		})
	}
}

type agentCallerKey struct{}

type authedServerStream struct {
	grpc.ServerStream
	ctx     context.Context
	recheck func() error
}

// RecvMsg authenticates again for every message: metrics streams stay open
// for as long as the agent runs, and revocation must not wait for that.
func (s *authedServerStream) RecvMsg(m any) error {
	if err := s.ServerStream.RecvMsg(m); err != nil {
		return err
	}
	return s.recheck()
}

func (s *authedServerStream) Context() context.Context { return s.ctx }

// OpenConsoleSession (v5.47.0) — issues a fresh HMAC-signed token
// for a VM console + the WebSocket URL. Same token shape as the
// existing HTTP `/api/vms/console-token` endpoint, so a kvmctl
// `console <vm>` flow can pick whichever transport is convenient.
//
// A console token opens a VM's screen and keyboard, so only a certified host
// gets one, and only for its own VMs. Users go through the HTTP endpoint,
// which checks their vm.console permission.
func (s *agentGRPCServer) OpenConsoleSession(ctx context.Context, req *agentpb.ConsoleRequest) (*agentpb.ConsoleResponse, error) {
	if req == nil || req.GetHostId() == "" || req.GetVmName() == "" {
		return nil, status.Error(codes.InvalidArgument, "host_id + vm_name required")
	}
	if caller := agentCallerFrom(ctx); !caller.certified || !sameAgentHost(caller.hostID, req.GetHostId()) {
		return nil, status.Error(codes.PermissionDenied, "console sessions need the enrolment certificate of the VM's own host")
	}
	token, exp, nonce, err := s.store.SignConsoleToken(req.GetHostId(), req.GetVmName())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	wsURL := "/api/console-ws/" + req.GetHostId() + "/" + req.GetVmName()
	return &agentpb.ConsoleResponse{
		WsUrl:     wsURL,
		Token:     token,
		ExpiresAt: exp,
		Nonce:     nonce,
	}, nil
}

// startGRPCServerOn binds an already-built grpc.Server to its own
// TCP listener. Used when the operator wants a dedicated gRPC port
// alongside the multiplexed-on-8190 path.
func startGRPCServerOn(addr string, srv *grpc.Server, onFailure ...func(error)) (stop func(), err error) {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	go func() {
		log.Printf("grpc agent service listening on %s (dedicated port)", addr)
		if err := srv.Serve(lis); err != nil && err != grpc.ErrServerStopped {
			log.Printf("grpc: serve exited: %v", err)
			for _, report := range onFailure {
				report(err)
			}
		}
	}()
	stop = func() {
		done := make(chan struct{})
		go func() { srv.GracefulStop(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			srv.Stop()
		}
		_ = lis.Close()
	}
	return stop, nil
}

// startGRPCServer is the legacy single-port helper kept for the
// integration test harness (spins up a throw-away gRPC server on
// an ephemeral port). Production code uses buildGRPCServer +
// multiplexing instead.
func startGRPCServer(addr string, store *Store, tlsCreds credentials.TransportCredentials) (stop func(), err error) {
	srv := buildGRPCServer(store)
	if tlsCreds != nil {
		// Legacy path — not used in prod. Rebuild with creds, but
		// keep the auth-stream interceptor so this code path still
		// enforces the host_id check (Tier 2 #9, v5.37.1).
		srv = grpc.NewServer(
			grpc.Creds(tlsCreds),
			grpc.StreamInterceptor(agentAuthStreamInterceptor(store)),
			grpc.UnaryInterceptor(agentAuthUnaryInterceptor(store)),
		)
		agentpb.RegisterAgentServiceServer(srv, &agentGRPCServer{store: store})
	}
	return startGRPCServerOn(addr, srv)
}

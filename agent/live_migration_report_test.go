package main

import (
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	agentpb "kvm-center/gen/agentpb"
)

type progressReceiver struct {
	agentpb.UnimplementedAgentServiceServer
	frames []*agentpb.MigrationProgress
}

func (p *progressReceiver) StreamMigrationProgress(stream agentpb.AgentService_StreamMigrationProgressServer) error {
	for {
		f, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return stream.SendAndClose(&agentpb.Ack{FramesAccepted: int32(len(p.frames))})
		}
		if err != nil {
			return err
		}
		p.frames = append(p.frames, f)
	}
}

// The server notifies with the last frame of a migration, before the command is
// answered. "exit status 1" would be all that the notification says.
func TestFailedLiveMigrationReportsTheReason(t *testing.T) {
	tlsServer := httptest.NewTLSServer(nil) // for its certificate
	defer tlsServer.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	received := &progressReceiver{}
	server := grpc.NewServer(grpc.Creds(credentials.NewServerTLSFromCert(&tlsServer.TLS.Certificates[0])))
	agentpb.RegisterAgentServiceServer(server, received)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	t.Setenv("KVM_CENTER_GRPC_ADDR", listener.Addr().String())
	oldURL := telemetryServerURL
	telemetryServerURL = "https://server.example.test:8190"
	defer func() { telemetryServerURL = oldURL }()

	f := newFakeHosts(t)
	f.write("hook", `[ "$cmd" = migrate ] && { printf 'Migration: [ 0.33 %%]\rMigration: [17.33 %%]\r\n' >&2; echo "error: Storage pool not found: no storage pool with matching target path '/srv/vms'" >&2; exit 1; }`)
	if _, err := runLiveMigrateWithProgress([]string{"migrate", "web"}, "m1", "web", "192.0.2.20"); err == nil {
		t.Fatal("no error")
	}
	if len(received.frames) == 0 {
		t.Fatal("nothing was reported")
	}
	last := received.frames[len(received.frames)-1]
	if last.GetPhase() != "failed" || !strings.Contains(last.GetError(), "The destination has no storage pool for /srv/vms") || strings.Contains(last.GetError(), "Migration: [") {
		t.Errorf("last frame: %s, %q", last.GetPhase(), last.GetError())
	}
}

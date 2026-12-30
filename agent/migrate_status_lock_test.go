package main

import (
	"net"
	"testing"
	"time"
)

// The server polls the status of a migration while the agent reports progress
// to it. A server that takes the connection and then says nothing must not
// keep the agent from answering others, or from starting.
func TestMigrationStatusAnswersWhileServerIsSilent(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	t.Setenv("KVM_CENTER_GRPC_ADDR", silent.Addr().String())
	oldURL := telemetryServerURL
	telemetryServerURL = "https://server.example.test:8190"
	defer func() { telemetryServerURL = oldURL }()
	f := newFakeHosts(t)
	f.addVM("src", "web", fakeUUID, "shut off", "qcow2", "guest data")

	within := func(what string, do func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { do(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Errorf("%s waits for the server", what)
			<-done
		}
	}
	within("the start", func() { startOfflineMigrate("web", "198.51.100.2", "m1", false, "tls", MTLSOptions{}) })
	within("the status", func() {
		if s := getMigStatus(); !s.Active || s.MigrationID != "m1" {
			t.Errorf("status %+v", s)
		}
	})

	migStatusMu.Lock()
	cancel := migCancel
	migStatusMu.Unlock()
	if cancel != nil {
		cancel()
	}
	for end := time.Now().Add(20 * time.Second); getMigStatus().Active && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if s := getMigStatus(); s.Active || s.Error != "cancelled by operator" {
		t.Errorf("after the end: %+v", s)
	}
}

package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kvm-center/internal/models"
)

func TestDuplicateVMAdmission(t *testing.T) {
	for _, tc := range []struct {
		action, uuid, name string
	}{
		{"START", "fixture-uuid", "fixture-vm"},
		{"start", "", "fixture-vm"},
		{"POWER_CYCLE", "FIXTURE-UUID", ""},
		{"REVERT_SNAPSHOT", "fixture-uuid", "fixture-vm"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			s, u := migrationFixture(t)
			var calls atomic.Int32
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/command" {
					calls.Add(1)
				}
				_, _ = w.Write([]byte(`{"success":true,"message":"done"}`))
			}))
			defer agent.Close()
			s.hosts["source"].AgentPort = agent.Listener.Addr().(*net.TCPAddr).Port
			s.vms["source"][0].State = models.VMStopped
			s.vms["target"] = []*models.VM{{UUID: "fixture-uuid", Name: "renamed", HostID: "target", State: models.VMStopped}}
			req := models.APICommandRequest{RequestID: "first", HostID: "source", VMUUID: tc.uuid, VMName: tc.name, Action: tc.action}
			s.roles["migration-role"].Permissions = []string{models.PermVMLifecycle, models.PermVMSnapshot}
			viewer := &models.User{ID: "viewer", Enabled: true}
			s.users[viewer.ID] = viewer
			if w := migrationRequest(s, viewer, req); w.Code != http.StatusForbidden {
				t.Fatalf("permission check: %d %s", w.Code, w.Body)
			}
			w := migrationRequest(s, u, req)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "multiple hosts") || calls.Load() != 0 {
				t.Fatalf("conflicting command: %d %s, %d calls", w.Code, w.Body, calls.Load())
			}
			if e := s.commandLog.List(1)[0]; e.Outcome != "failed" || e.StatusCode != http.StatusConflict {
				t.Fatalf("refusal left a lock: %+v", e)
			}
			stop := models.APICommandRequest{RequestID: "stop", HostID: "source", VMUUID: "fixture-uuid", Action: "FORCESTOP"}
			if w := migrationRequest(s, u, stop); w.Code != http.StatusOK || calls.Load() != 1 {
				t.Fatalf("shutdown: %d %s", w.Code, w.Body)
			}
			s.mu.Lock()
			s.vms["target"] = []*models.VM{{UUID: "other", Name: "fixture-vm", HostID: "target"}}
			s.mu.Unlock()
			if w := migrationRequest(s, u, req); w.Code != http.StatusConflict || w.Header().Get("X-Command-Replayed") != "true" || calls.Load() != 1 {
				t.Fatalf("cached refusal: %d %s", w.Code, w.Body)
			}
			req.RequestID = "second"
			if w := migrationRequest(s, u, req); w.Code != http.StatusOK || calls.Load() != 2 {
				t.Fatalf("new command after convergence: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestDuplicateVMPendingRetry(t *testing.T) {
	s, u := migrationFixture(t)
	s.roles["migration-role"].Permissions = []string{models.PermVMLifecycle}
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("pending retry dispatched again")
	}))
	defer agent.Close()
	s.hosts["source"].AgentPort = agent.Listener.Addr().(*net.TCPAddr).Port
	s.vms["target"] = []*models.VM{{UUID: "FIXTURE-UUID", HostID: "target", State: models.VMRunning}}
	s.commandLog.Record(&models.CommandLogEntry{RequestID: "pending", Action: "START", VMUUID: "fixture-uuid", HostID: "source", Outcome: "pending", SubmittedAt: time.Now()})
	w := migrationRequest(s, u, models.APICommandRequest{RequestID: "pending", Action: "START", HostID: "source", VMUUID: "fixture-uuid"})
	if w.Code != http.StatusAccepted || s.commandLog.List(1)[0].Outcome != "pending" {
		t.Fatalf("pending retry: %d %s", w.Code, w.Body)
	}
}

func TestDuplicateVMReportFreshness(t *testing.T) {
	s, _ := migrationFixture(t)
	now := time.Now()
	req := models.APICommandRequest{HostID: "source", VMName: "fixture-vm"}
	s.vms["target"] = []*models.VM{{UUID: "other", Name: "fixture-vm"}, {UUID: "FIXTURE-UUID", Name: "renamed"}}
	s.hosts["target"].LastSeen = now.Add(-hostOfflineAfter)
	if uuid, peer := s.powerTarget(req, now); uuid != "fixture-uuid" || peer != peerRecent {
		t.Fatal("missed peer at freshness boundary")
	}
	if uuid, peer := s.powerTarget(req, now.Add(time.Nanosecond)); uuid != "fixture-uuid" || peer != peerUnconfirmed {
		t.Fatal("expired peer must be classified as unconfirmed, not fresh or absent")
	}
	req.VMName = "unknown"
	if uuid, peer := s.powerTarget(req, now); uuid != "" || peer != peerAbsent {
		t.Fatal("resolved a name outside the requested host")
	}
}

// A missing heartbeat does not stop a guest or retire its definition.
func TestDuplicateVMSilentPeer(t *testing.T) {
	s, u := migrationFixture(t)
	s.roles["migration-role"].Permissions = []string{models.PermVMLifecycle, models.PermVMSnapshot}
	var calls atomic.Int32
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/command" {
			calls.Add(1)
		}
		_, _ = w.Write([]byte(`{"success":true,"message":"done"}`))
	}))
	defer agent.Close()
	s.hosts["source"].AgentPort = agent.Listener.Addr().(*net.TCPAddr).Port
	s.hosts["target"].LastSeen = time.Now().Add(-hostOfflineAfter - time.Minute)
	s.vms["source"][0].State = models.VMStopped
	s.vms["target"] = []*models.VM{{UUID: "FIXTURE-UUID", Name: "renamed", HostID: "target", State: models.VMRunning}}
	if s.GetVMByUUID("fixture-uuid").HostID != "source" {
		t.Fatal("fixture must rank the retained source first")
	}
	command := func(id, action, uuid string, want int) {
		t.Helper()
		req := models.APICommandRequest{RequestID: id, HostID: "source", VMName: "fixture-vm", VMUUID: uuid, Action: action}
		w := migrationRequest(s, u, req)
		if id == "silent" && !strings.Contains(w.Body.String(), "offline host") {
			t.Errorf("missing offline host guidance: %s", w.Body)
		}
		if w.Code != want || want == 409 && !strings.Contains(w.Body.String(), "multiple hosts") {
			t.Fatalf("%s: got %d %s, want %d", id, w.Code, w.Body, want)
		}
	}
	command("silent", "START", "fixture-uuid", 409)
	command("by-name", "START", "", 409)
	command("cycle", "POWER_CYCLE", "fixture-uuid", 409)
	command("revert", "REVERT_SNAPSHOT", "fixture-uuid", 409)
	if calls.Load() != 0 {
		t.Fatal("power command dispatched during outage")
	}
	command("shutdown", "STOP", "fixture-uuid", 200)
	report := func(errText string, vms ...models.VM) {
		t.Helper()
		if err := s.ApplyTelemetry(&models.TelemetryPayload{HostID: "target", Timestamp: time.Now(), LibvirtError: errText, VMs: vms}); err != nil {
			t.Fatal(err)
		}
	}
	report("libvirt unavailable")
	command("blind", "START", "fixture-uuid", 409)
	report("", models.VM{UUID: "fixture-uuid", Name: "renamed", State: models.VMStopped})
	command("reconnected", "START", "fixture-uuid", 409)
	report("")
	command("silent", "START", "fixture-uuid", 409)
	command("resolved", "START", "fixture-uuid", 200)
	if calls.Load() != 2 {
		t.Fatalf("expected only shutdown and recovered start, got %d", calls.Load())
	}
}

func TestDuplicateVMRetainedAcrossPruneAndRestart(t *testing.T) {
	s, _ := migrationFixture(t)
	old := time.Now().Add(-phantomHostPruneAfterDefault - time.Hour)
	s.hosts["target"].LastSeen = old
	s.hosts["source"].LastSeen = old
	s.hosts["unrelated"] = &models.Host{ID: "unrelated", LastSeen: old}
	s.vms["target"] = []*models.VM{{UUID: "FIXTURE-UUID", HostID: "target", State: models.VMStopped}}
	s.vms["unrelated"] = []*models.VM{{UUID: "other", Name: "fixture-vm", HostID: "unrelated"}}
	s.PrunePhantomHosts()
	if s.GetHost("unrelated") != nil || s.GetHost("target") == nil || s.GetHost("source") == nil || len(s.GetVMs("")) != 2 {
		t.Fatal("automatic pruning must keep both conflicting reports and prune only unrelated inventory")
	}
	if err := s.SaveChecked(); err != nil {
		t.Fatal(err)
	}
	restored := NewStore(s.dataFile)
	t.Cleanup(func() { restored.saveWG.Wait() })
	restored.PrunePhantomHosts()
	if len(restored.GetVMs("")) != 2 {
		t.Fatal("lost unresolved reports across restart")
	}
	if err := restored.ApplyTelemetry(&models.TelemetryPayload{HostID: "target", Timestamp: time.Now()}); err != nil {
		t.Fatal(err)
	}
	restored.PrunePhantomHosts()
	if restored.GetHost("source") != nil || restored.GetHost("target") == nil {
		t.Fatal("pruning did not resume after a complete report cleared the conflict")
	}
}

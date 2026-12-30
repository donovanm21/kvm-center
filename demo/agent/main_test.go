package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"go.mongodb.org/mongo-driver/mongo"

	"kvm-center/internal/models"
)

// Every record goes through BSON, as in the seeded database.
func stored[T any](t *testing.T, records ...any) []*T {
	t.Helper()
	cur, err := mongo.NewCursorFromDocuments(records, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := decodeAll[T](context.Background(), cur)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAgentsGetTheirSeededVMsAndPools(t *testing.T) {
	agents := newAgents(
		stored[models.Host](t, models.Host{ID: "a", AgentPort: 8101, MemTotalMB: 4096}, models.Host{ID: "b", AgentPort: 8102}),
		stored[models.VM](t, models.VM{UUID: "1", Name: "web", HostID: "a", State: models.VMRunning, MemTotalMB: 1024, CPUUsage: 12.5}, models.VM{UUID: "2", HostID: "b"}, models.VM{UUID: "3", HostID: "b"}),
		stored[models.StoragePool](t, models.StoragePool{Name: "default", HostID: "a", CapacityGB: 100}),
	)
	if len(agents) != 2 || agents[0].host.ID != "a" || agents[0].host.AgentPort != 8101 || agents[0].host.MemTotalMB != 4096 {
		t.Fatalf("hosts: %+v", agents)
	}
	if len(agents[0].vms) != 1 || len(agents[1].vms) != 2 {
		t.Fatalf("VMs of the hosts: %d and %d, want 1 and 2", len(agents[0].vms), len(agents[1].vms))
	}
	if v := agents[0].vms[0]; v.Name != "web" || v.State != models.VMRunning || v.MemTotalMB != 1024 || agents[0].baseline.vmCPU["1"] != 12.5 {
		t.Fatalf("VM: %+v", v)
	}
	if len(agents[0].storage) != 1 || agents[0].storage[0].CapacityGB != 100 {
		t.Fatalf("pools: %+v", agents[0].storage)
	}
}

// The server records a migration as complete when the agent answers, so the
// answer must come after the VM has moved to the host with that address.
func TestMigrateAnswersWhenTheVMHasMoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents := newAgents(
			[]*models.Host{{ID: "a", IP: "192.0.2.11"}, {ID: "b", IP: "192.0.2.12"}, {ID: "c", IP: "192.0.2.13"}},
			[]*models.VM{{UUID: "1", Name: "web", HostID: "a", State: models.VMRunning}}, nil)
		initFleet(agents)
		for _, a := range agents {
			fleet.setPaused(a.host.ID, true) // no reports
		}
		w := httptest.NewRecorder()
		agents[0].handleCommand(w, httptest.NewRequest("POST", "/command",
			strings.NewReader(`{"action":"MIGRATE","vm_uuid":"1","vm_name":"web","params":{"destination":"192.0.2.13"}}`)))
		if len(agents[0].vms) != 0 || len(agents[1].vms) != 0 || len(agents[2].vms) != 1 {
			t.Fatalf("answered %s with %d, %d and %d VMs on the hosts, want 0, 0 and 1",
				w.Body, len(agents[0].vms), len(agents[1].vms), len(agents[2].vms))
		}
		synctest.Wait()
	})
}

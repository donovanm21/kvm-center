package main

import (
	"context"
	"testing"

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

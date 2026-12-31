package main

import (
	"testing"
	"time"

	"kvm-center/internal/models"
)

func TestRecoveryUsesTheBoundGuestAfterNameReuse(t *testing.T) {
	const uuid = "12345678-abcd-4321-a123-123456789abc"
	for _, action := range []string{"START", "FORCESTOP", "DELETE_VM", "SNAPSHOT", "DELETE_SNAPSHOT"} {
		for label, submitted := range map[string]string{"name-only": "", "name-and-uuid": uuid} {
			t.Run(action+"/"+label, func(t *testing.T) {
				ctx := t.Context()
				db, path := newTestOpsStore(t)
				prev := ops
				ops = db
				t.Cleanup(func() { ops = prev })
				req := models.CommandRequest{RequestID: "req_recovery", Action: action, VMName: "web", VMUUID: submitted, Params: map[string]string{"name": "s"}}
				if ok, err := db.ledgerClaim(ctx, req); !ok || err != nil {
					t.Fatalf("claim: %v %v", ok, err)
				}
				resolved := req
				resolved.VMUUID = uuid
				if err := db.bindResolved(ctx, req, resolved); err != nil {
					t.Fatal(err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				reopened, err := OpenOperationsStore(path)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				op, err := reopened.Get(ctx, req.RequestID)
				if err != nil || op == nil {
					t.Fatalf("load: %v", err)
				}
				deps, probe := newReconcileDeps(t)
				probe.now = time.Now()
				probe.state[uuid], probe.state["web"] = vmStateStopped, vmStateRunning
				want := OpStateFailed
				switch action {
				case "FORCESTOP":
					probe.state[uuid], probe.state["web"] = vmStateRunning, vmStateStopped
				case "DELETE_VM":
					probe.state["web"] = vmStateMissing
					want = OpStateUnknown
				case "SNAPSHOT":
					probe.snapshots["web/s"] = true
				case "DELETE_SNAPSHOT":
					probe.snapshots[uuid+"/s"] = true
				}
				reconcileBootRow(ctx, reopened, op, deps)
				got, err := reopened.Get(ctx, req.RequestID)
				if err != nil || got == nil {
					t.Fatalf("reload: %v", err)
				}
				if got.State != want {
					t.Fatalf("got %s based on the old name, want %s for the bound UUID", got.State, want)
				}
				if got.VMUUID != submitted || got.VMName != req.VMName {
					t.Fatal("changed the submitted binding")
				}
			})
		}
	}
}

func TestRecoveryBeforeBindingDoesNotProbeTheName(t *testing.T) {
	store := withOpsStore(t)
	req := models.CommandRequest{Action: "START", VMName: "web", RequestID: "req_unbound"}
	if ok, err := store.ledgerClaim(t.Context(), req); !ok || err != nil {
		t.Fatalf("claim: %v %v", ok, err)
	}
	op, err := store.Get(t.Context(), req.RequestID)
	if err != nil || op == nil {
		t.Fatalf("load: %v", err)
	}
	deps, probe := newReconcileDeps(t)
	probe.now = time.Now()
	deps.domainState = func(string) (vmState, error) { t.Fatal("probed an unbound VM"); return vmStateOther, nil }
	reconcileBootRow(t.Context(), store, op, deps)
	got, err := store.Get(t.Context(), req.RequestID)
	if err != nil || got == nil || got.State != OpStateUnknown {
		t.Fatalf("got %+v, %v", got, err)
	}
}

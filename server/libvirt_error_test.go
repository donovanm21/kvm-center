package main

import (
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// A restart of libvirtd must not look like a host without VMs: whoever drains
// the host would then switch it off with all of them.
func TestHostKeepsItsVMsWhileLibvirtDoesNotAnswer(t *testing.T) {
	s := newTestStore(t)
	report := func(p models.TelemetryPayload) {
		t.Helper()
		p.HostID, p.Timestamp = "hv1", time.Now()
		if err := s.ApplyTelemetry(&p); err != nil {
			t.Fatal(err)
		}
	}
	report(models.TelemetryPayload{
		VMs:     []models.VM{{UUID: "u1", Name: "web", State: models.VMRunning}},
		Storage: []models.StoragePool{{Name: "default"}},
	})
	report(models.TelemetryPayload{LibvirtError: "virsh list: failed to connect to the hypervisor"})

	vms, h := s.GetVMs("hv1"), s.GetHost("hv1")
	if len(vms) != 1 || vms[0].State != models.VMRunning || h.VMCount != 1 || len(s.GetStorage("hv1")) != 1 {
		t.Errorf("the host has %d VMs, a count of %d and %d pools", len(vms), h.VMCount, len(s.GetStorage("hv1")))
	}
	problems := func() (n int) {
		for _, p := range computeProblems(s, nil, nil) {
			if p.Resource == "host/hv1" && strings.Contains(p.Summary, "failed to connect") {
				n++
			}
		}
		return n
	}
	if problems() != 1 || checkHypervisors(s).Status != healthStatusRed {
		t.Errorf("%d problems shown, hypervisors %+v", problems(), checkHypervisors(s))
	}

	report(models.TelemetryPayload{})
	if len(s.GetVMs("hv1")) != 0 || problems() != 0 {
		t.Errorf("after an empty list from libvirt: %d VMs, %d problems", len(s.GetVMs("hv1")), problems())
	}
}

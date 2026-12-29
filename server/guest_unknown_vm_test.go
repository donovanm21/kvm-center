package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

func postGuestReport(s *Store, body string) int {
	w := httptest.NewRecorder()
	handleGuestTelemetry(s)(w, httptest.NewRequest(http.MethodPost, "/api/guest-telemetry", strings.NewReader(body)))
	return w.Code
}

// Guests have no credentials, so a report may only be stored for a VM that a
// host has reported.
func TestGuestReportForUnknownVMIsNotStored(t *testing.T) {
	s := newTestStore(t)
	const vm = "22222222-2222-4222-8222-222222222222"
	for i := range 5 {
		if code := postGuestReport(s, fmt.Sprintf(`{"vm_uuid":"%08d-0000-4000-8000-000000000000","hostname":"x"}`, i)); code != http.StatusNotFound {
			t.Fatalf("report for an unknown VM: status %d, want 404", code)
		}
	}
	early := `{"vm_uuid":"` + strings.ToUpper(vm) + `","hostname":"web"}`
	if code := postGuestReport(s, early); code != http.StatusNotFound {
		t.Fatalf("report before the host knows the VM: status %d, want 404", code)
	}
	if len(s.guestData) != 0 {
		t.Fatalf("%d reports were stored", len(s.guestData))
	}

	// The guest repeats its report, which counts once the host has caught up.
	if err := s.ApplyTelemetry(&models.TelemetryPayload{HostID: "hv01", VMs: []models.VM{{UUID: vm, Name: "web", State: models.VMRunning,
		Networks: []models.VMNetwork{{MAC: "52:54:00:00:00:01"}}}}}); err != nil {
		t.Fatal(err)
	}
	if code := postGuestReport(s, early); code != http.StatusOK || s.guestData[vm] == nil {
		t.Fatalf("report for a known VM: status %d, stored %v", code, s.guestData[vm] != nil)
	}
	// A cloned guest claims an unknown UUID and is matched by its MAC address.
	if code := postGuestReport(s, `{"vm_uuid":"33333333-3333-4333-8333-333333333333","interfaces":[{"mac":"52:54:00:00:00:01"}]}`); code != http.StatusOK || len(s.guestData) != 1 {
		t.Fatalf("report matched by MAC: status %d, %d entries", code, len(s.guestData))
	}
}

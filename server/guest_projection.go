package main

import (
	"strings"
	"time"

	"kvm-center/internal/models"
)

// Receipt time, not the guest's clock, defines the retained five-minute window.
// Unknown/future receipt times cannot establish current guest availability.
func guestReportFresh(entry *guestEntry, now time.Time) bool {
	return entry != nil && !entry.UpdatedAt.IsZero() && !entry.UpdatedAt.After(now) && now.Sub(entry.UpdatedAt) <= guestToolsFreshness
}

// guestVMView projects onto a copy while the caller holds the store read lock.
// Expiry changes availability only: original reports, cached inventory, opaque
// BSON, timestamps and queued instructions remain untouched for recovery.
func (s *Store) guestVMView(v *models.VM, now time.Time) *models.VM {
	if v == nil {
		return nil
	}
	cp := *v
	// Notes are independent retained metadata, even without a fresh guest report.
	if notes, ok := s.vmNotes[strings.ToLower(v.UUID)]; ok {
		cp.Notes = notes
	}
	entry := s.guestData[strings.ToLower(v.UUID)]
	if cp.GuestSource == "kvm-tools" {
		clearStaleGuestData(&cp)

	}
	cp.KVMToolsUpdateByHand = false
	if guestReportFresh(entry, now) {
		s.applyVMSideDataAt(&cp, now)
		cp.KVMToolsUpdateByHand = !guestUpdateFits(entry.Payload.UpdateOS, entry.Payload.Arch)
	}
	// Queue visibility is independent of report availability. This never consumes it.
	// What waits for a guest that cannot take it is not shown as on its way.
	cp.KVMToolsUpdateQueued = s.guestUpdateQueuedLocked(strings.ToLower(v.UUID)) && !cp.KVMToolsUpdateByHand
	cp.GuestIPs = append([]string(nil), cp.GuestIPs...)
	cp.GuestFS = append([]models.GuestFS(nil), cp.GuestFS...)
	cp.GuestInterfaces = append([]models.GuestInterface(nil), cp.GuestInterfaces...)
	for i := range cp.GuestInterfaces {
		cp.GuestInterfaces[i].Addrs = append([]string(nil), cp.GuestInterfaces[i].Addrs...)
	}
	return &cp
}

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// server/docs/api.md promises an event for every endpoint that changes state.
func TestEveryChangeIsInTheAuditLog(t *testing.T) {
	const alarm = `{"id":"a1","name":"CPU","enabled":true,"metric":"host.cpu_percent","threshold":90,"for_seconds":60,"severity":"warning"}`
	const uuid = "11111111-2222-4333-8444-555555555555"
	for _, c := range []struct {
		label, body string
		handler     func(*Store) http.HandlerFunc
		status      int
		action      string
		success     bool
		detail      map[string]string
	}{
		{"alarms", "[" + strings.Replace(alarm, "90", "80", 1) + "," + strings.NewReplacer("a1", "a2", "CPU", "second").Replace(alarm) + "]",
			handleResourceAlarms, 200, "alarms.update", true, map[string]string{"changed": "CPU", "added": "second", "removed": "gone"}},
		{"alarms, unchanged", "[" + alarm + "," + strings.NewReplacer("a1", "a9", "CPU", "gone").Replace(alarm) + "]",
			handleResourceAlarms, 200, "alarms.update", true, map[string]string{}},
		{"kvm-tools", `{"request_id":"r1","uuids":["` + uuid + `"]}`, handleKVMToolsUpdate, 200, "kvm-tools.queue-update", true, map[string]string{"vms": uuid}},
		{"kvm-tools, unknown VM", `{"request_id":"r2","uuids":["` + strings.Replace(uuid, "1", "9", 1) + `"]}`,
			handleKVMToolsUpdate, 409, "kvm-tools.queue-update", false, nil},
		{"disk, refused", `{"version":1,"request_id":"g1","guest_session":"` + strings.Repeat("a", 64) + `","target":{"vm_uuid":"` + uuid + `","disk_serial":"d1","filesystem_uuid":"` + uuid + `","filesystem_type":"ext4","layout":"whole-disk"},"desired_bytes":8192}`,
			handleGuestGrow, 409, "vm.disk.grow", false, map[string]string{"request": "g1", "filesystem": uuid, "bytes": "8192"}},
		{"migration record", `{"id":"m1","vm_name":"web","source_host":"h1","dest_host":"h2","status":"complete"}`,
			handlePostMigration, 200, "migration.record", true, map[string]string{"vm": "web", "source": "h1", "destination": "h2", "status": "complete"}},
	} {
		t.Run(c.label, func(t *testing.T) {
			store := newTestStore(t)
			store.hosts["h1"] = &models.Host{ID: "h1"}
			store.vms["h1"] = []*models.VM{{UUID: uuid, Name: "web", HostID: "h1"}}
			put := httptest.NewRequest(http.MethodPut, "/api/alarms", strings.NewReader("["+alarm+","+strings.NewReplacer("a1", "a9", "CPU", "gone").Replace(alarm)+"]"))
			setup := httptest.NewRecorder()
			if handleResourceAlarms(store)(setup, put); setup.Code != 200 {
				t.Fatal(setup.Body)
			}
			store.mu.Lock() // saving goes on in the background
			store.audit = nil
			store.mu.Unlock()

			method := http.MethodPost
			if c.action == "alarms.update" {
				method = http.MethodPut
			}
			r := httptest.NewRequest(method, "/", strings.NewReader(c.body))
			r = r.WithContext(context.WithValue(r.Context(), userCtxKey, &models.User{ID: "u1", Username: "op"}))
			w := httptest.NewRecorder()
			c.handler(store)(w, r)
			if w.Code != c.status {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			events, _ := store.GetAuditEvents(AuditFilter{})
			if len(events) != 1 {
				t.Fatalf("%d events", len(events))
			}
			ev := events[0]
			if ev.Action != c.action || ev.Success != c.success || ev.ActorName != "op" {
				t.Errorf("event %+v", ev)
			}
			if c.label == "alarms, unchanged" && len(ev.Detail) != 0 {
				t.Errorf("unchanged alarms are reported: %v", ev.Detail)
			}
			for k, want := range c.detail {
				if ev.Detail[k] != want {
					t.Errorf("%s = %q, want %q", k, ev.Detail[k], want)
				}
			}
		})
	}
}

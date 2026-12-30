package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"kvm-center/internal/models"
)

func TestRecentTasksByTarget(t *testing.T) {
	for _, scope := range []string{"user.manage", "vm.view"} {
		t.Run(scope, func(t *testing.T) {
			s, do := scopedTokenClient(t, scope)
			now := time.Now()
			for i, e := range []models.CommandLogEntry{
				{RequestID: "same-name", ActorID: "u1", HostID: "other", VMUUID: "two", VMName: "web"},
				{RequestID: "other-user", ActorID: "u2", HostID: "dest", VMUUID: "one", VMName: "web"},
				{RequestID: "host-only", ActorID: "u1", HostID: "dest"},
				{RequestID: "after", ActorID: "u1", HostID: "dest", VMUUID: "one", VMName: "web"},
				{RequestID: "before", ActorID: "u1", HostID: "source", VMUUID: "ONE", VMName: "original"},
				{RequestID: "unbound", ActorID: "u1", HostID: "source", VMName: "web"},
			} {
				e.SubmittedAt = now.Add(-time.Duration(i) * time.Minute)
				e.Action = "START"
				e.Outcome = "success"
				s.commandLog.Record(&e)
			}
			other := []string{}
			first := "after"
			host := []string{"host-only", "after"}
			if scope == "user.manage" {
				first = "other-user"
				other = []string{"other-user"}
				host = append([]string{first}, host...)
			}
			for query, want := range map[string][]string{
				"host_id=dest":                   host,
				"request_id=before&limit=1":      {"before"},
				"request_id=Before":              {},
				"request_id=other-user":          other,
				"request_id=before&host_id=dest": {},
				"vm_uuid=one&limit=1":            {first},
				"vm_uuid=one&host_id=source":     {"before"},
				"vm_uuid=missing":                {},
				"limit=1":                        {"same-name"},
			} {
				w := do("GET", "/api/tasks/recent?"+query, "")
				var got struct {
					Entries []models.CommandLogEntry
					Count   int
				}
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
					t.Fatalf("%s: %d %v", query, w.Code, err)
				}
				ids := []string{}
				for _, entry := range got.Entries {
					ids = append(ids, entry.RequestID)
				}
				if !reflect.DeepEqual(ids, want) || got.Count != len(want) {
					t.Errorf("%s: got %v count %d, want %v", query, ids, got.Count, want)
				}
			}
			for _, query := range []string{"request_id=", "request_id=a&request_id=b", "host_id=", "vm_uuid=", "host_id=a&host_id=b", "vm_uuid=x&vm_uuid=y"} {
				if w := do("GET", "/api/tasks/recent?"+query, ""); w.Code != http.StatusBadRequest {
					t.Errorf("%s: status %d, want 400", query, w.Code)
				}
			}
		})
	}
}

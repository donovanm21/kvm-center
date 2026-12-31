package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

func TestAlarmScopeSnapshot(t *testing.T) {
	// Old snapshots must remain readable. Servers predating alarm scopes
	// reject newer tokens, even after revocation.
	for _, scope := range []string{"user.manage", "alarm.view", "alarm.acknowledge"} {
		t.Run(scope, func(t *testing.T) {
			token := &models.APIToken{ID: "id", OwnerID: "owner", Hash: strings.Repeat("0", 64), Revoked: true, Scopes: []string{scope}}
			data, err := json.Marshal(map[string]any{"api_tokens": map[string]*models.APIToken{"id": token}})
			if err != nil {
				t.Fatal(err)
			}
			var snapshot persistData
			if err := json.Unmarshal(data, &snapshot); err != nil {
				t.Fatal(err)
			}
			if got := snapshot.APITokens[token.ID]; got == nil || !got.Revoked || len(got.Scopes) != 1 || got.Scopes[0] != scope {
				t.Fatal("lost revoked scope")
			}
		})
	}
}

func TestAlarmDelegation(t *testing.T) {
	view := []string{"alarm.view"}
	ack := []string{"alarm.acknowledge"}
	both := []string{"alarm.view", "alarm.acknowledge"}
	manage := []string{"user.manage"}
	for _, tc := range []struct {
		name                string
		permissions, scopes []string
		read, write, rules  int
	}{
		{"reader", view, nil, 200, 403, 403},
		{"ack alone", ack, nil, 403, 403, 403},
		{"responder", both, both, 200, 200, 403},
		{"narrow responder", both, view, 200, 403, 403},
		{"missing read scope", both, ack, 403, 403, 403},
		{"cannot elevate owner", view, both, 200, 403, 403},
		{"wildcard token", view, []string{"admin"}, 200, 403, 403},
		{"mismatched legacy scope", both, manage, 403, 403, 403},
		{"legacy manager", manage, nil, 200, 200, 200},
		{"legacy scope", manage, manage, 200, 200, 200},
		{"narrow manager", manage, view, 200, 403, 403},
		{"narrow admin", []string{"admin"}, view, 200, 403, 403},
		{"admin responder", []string{"admin"}, both, 200, 200, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := episodeFixture(t)
			s.roles["oncall"] = &models.Role{ID: "oncall", Name: "On call", Permissions: tc.permissions}
			s.groups["team"] = &models.Group{ID: "team", Name: "Team", RoleIDs: []string{"oncall"}}
			s.users["u1"].GroupIDs = []string{"team"}
			bearer, _, err := s.CreateAPIToken("alarm", "u1", "user", time.Time{}, tc.scopes)
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			mux.Handle("/api/alarms/episodes", alarmEpisodesRoute(s))
			mux.Handle("/api/alarms", requirePerm(s, "user.manage", handleResourceAlarms(s)))
			handler := authMiddleware(s, mux)
			check := func(method, path string, want int) {
				t.Helper()
				r := httptest.NewRequest(method, "/api/alarms"+path, nil)
				r.Header.Set("Authorization", "Bearer "+bearer)
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("%s %s got %d, want %d", method, path, w.Code, want)
				}
			}
			const target = "/episodes?vm_uuid=fixture-uuid"
			check("GET", "/episodes?scope=fleet", tc.read)
			check("GET", target, tc.read)
			check("GET", "", tc.rules)
			rows, _ := s.objectAlarms(alarmObject{VMUUID: "fixture-uuid"})
			check("POST", target+"&acknowledge="+rows[0].ID, tc.write)
			rows, _ = s.objectAlarms(alarmObject{VMUUID: "fixture-uuid"})
			if (rows[0].AckBy == "alice") != (tc.write == 200) {
				t.Fatal("unexpected acknowledgment")
			}
			if err := s.UpdateRole("oncall", func(r *models.Role) error { r.Permissions = nil; return nil }); err != nil {
				t.Fatal(err)
			}
			check("GET", target, 403)
			check("POST", target+"&acknowledge="+rows[0].ID, 403)
		})
	}
}

package main

import (
	"context"
	"encoding/json"
	"kvm-center/internal/models"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func episodeFixture(t *testing.T) (*Store, time.Time) {
	t.Helper()
	s := newTestStore(t)
	now := time.Now().UTC().Add(-time.Minute)
	seedAlarmMetricInventory(s, now)
	s.alarms = []*models.Alarm{
		{ID: "vm", Name: "Autostart", Severity: "critical", Enabled: true, Metric: alarmVMStopped},
		{ID: "pool", Name: "Space", Severity: "warning", Enabled: true, Metric: alarmPoolUsed, Threshold: 80},
	}
	if events := s.evaluateResourceAlarms(now); len(events) != 2 {
		t.Fatal(events)
	}
	return s, now
}

func TestAlarmEpisodeNameReuseStartsNewOccurrence(t *testing.T) {
	s, now := episodeFixture(t)
	s.vms["fixture-host"][0].UUID = "replacement"
	events := s.evaluateResourceAlarms(now.Add(time.Second))
	if len(events) != 1 || events[0].Type != "alarm.fired" || events[0].Detail["alarm_id"] != "vm" {
		t.Fatalf("replacement VM inherited previous alarm: %v", events)
	}
}

func TestAlarmEpisodeScopeAndRecovery(t *testing.T) {
	s, now := episodeFixture(t)
	route := alarmEpisodesRoute(s)
	call := func(method, query, role string, want int, scopes ...string) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "/api/alarms/episodes?"+query, nil)
		if role != "" {
			u := &models.User{ID: "u1", Username: "alice", Enabled: true, RoleIDs: []string{role}}
			r = r.WithContext(context.WithValue(r.Context(), userCtxKey, u))
		}
		if len(scopes) > 0 {
			r = r.WithContext(context.WithValue(r.Context(), tokenScopesCtxKey, scopes))
		}
		w := httptest.NewRecorder()
		route.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, query, w.Code, want, w.Body)
		}
		return w.Body.Bytes()
	}
	get := func(q string) []alarmEpisode {
		t.Helper()
		var body struct {
			Entries     []alarmEpisode
			EvaluatedAt time.Time `json:"evaluated_at"`
		}
		if err := json.Unmarshal(call("GET", q, "role_admin", 200), &body); err != nil || body.EvaluatedAt.IsZero() {
			t.Fatalf("bad response: %v", err)
		}
		return body.Entries
	}
	const vm = "vm_uuid=FIXTURE-UUID"
	const host = "host_id=fixture-host"
	for _, q := range []string{"", vm + "&" + vm, host + "&" + vm, "vm_uuid=%20", host + "&unknown=1"} {
		call("GET", q, "role_admin", 400)
	}
	call("GET", vm, "", 401)
	call("GET", host, "role_viewer", 403)
	call("GET", vm, "role_admin", 403, "vm.view")
	pool := get(host)
	entries := get(vm)
	if len(pool) != 1 || pool[0].Target != "fixture-host/pool" || pool[0].HostID != "fixture-host" || len(get("host_id=fixture")) != 0 ||
		len(entries) != 1 || entries[0].VMUUID != "fixture-uuid" || entries[0].ID == "" || !entries[0].FiredAt.Equal(now) {
		t.Fatal(pool, entries)
	}
	const fleet = "scope=fleet"
	call("GET", fleet, "", 401)
	call("GET", fleet, "role_viewer", 403)
	call("GET", fleet, "role_admin", 403, "vm.view")
	for _, q := range []string{"scope=all", fleet + "&" + vm, fleet + "&" + fleet, fleet + "&acknowledge=foo", fleet + "&bad=%ZZ"} {
		call("GET", q, "role_admin", 400)
	}
	if all := get(fleet); len(all) != 2 || all[0].ID >= all[1].ID ||
		!(all[0].ID == entries[0].ID && all[1].ID == pool[0].ID || all[1].ID == entries[0].ID && all[0].ID == pool[0].ID) {
		t.Fatal("missing or unordered fleet alarms", all)
	}
	ack := "&acknowledge=" + entries[0].ID
	call("POST", fleet+ack, "role_admin", 400)
	call("POST", vm, "role_admin", 400)
	call("POST", vm+ack, "role_viewer", 403)
	call("POST", vm+ack, "role_admin", 403, "vm.view")
	call("POST", host+ack, "role_admin", 409)
	call("POST", vm+ack, "role_admin", 200)
	call("POST", vm+ack, "role_admin", 409)
	if e := get(vm)[0]; e.AckBy != "alice" || e.AckAt == nil || e.EndedAt != nil {
		t.Fatal(e)
	}
	yes := true
	logs, n := s.GetAuditEvents(AuditFilter{Action: AuditAlarmAcknowledge, Success: &yes})
	if n != 1 || logs[0].ActorID != "u1" || logs[0].Detail["episode_id"] != entries[0].ID {
		t.Fatal(logs)
	}
	s.saveWG.Wait()
	v := s.vms["fixture-host"][0]
	v.State = models.VMRunning
	// The seed's report is now over two minutes old. Do not infer a recovery.
	if ev := s.evaluateResourceAlarms(now.Add(time.Minute)); len(ev) != 0 || !get(vm)[0].Paused {
		t.Fatal("stale host cleared alarm", ev)
	}
	s.hosts["fixture-host"].LastSeen = now.Add(time.Minute)
	if ev := s.evaluateResourceAlarms(now.Add(time.Minute)); len(ev) != 1 || ev[0].Type != "alarm.cleared" {
		t.Fatal(ev)
	}
	v.State = models.VMStopped
	s.evaluateResourceAlarms(now.Add(61 * time.Second))
	call("POST", vm+ack, "role_admin", 409)
	if all := get(fleet); len(all) != 3 || all[0].EndedAt != nil || all[1].EndedAt != nil ||
		all[2].ID != entries[0].ID || all[2].AckBy != "alice" || all[2].EndReason != "recovered" {
		t.Fatal("lost fleet occurrence on recovery", all)
	}
	rows := get(vm)
	if len(rows) != 2 || rows[0].AckAt != nil || rows[0].ID == rows[1].ID || rows[1].EndReason != "recovered" || rows[1].AckBy != "alice" {
		t.Fatal(rows)
	}
	s.saveWG.Wait()
	if err := s.SetResourceAlarms([]*models.Alarm{}); err != nil {
		t.Fatal(err)
	}
	rows, at := s.objectAlarms(alarmObject{VMUUID: v.UUID})
	if at != nil || len(rows) != 2 || rows[0].EndReason != "definition_changed" {
		t.Fatal(rows, at)
	}
	s.saveWG.Wait()
	loaded := NewStore(s.dataFile)
	defer loaded.saveWG.Wait()
	if rows, at := loaded.objectAlarms(alarmObject{VMUUID: v.UUID}); at != nil || len(rows) != 0 {
		t.Fatal("transient history leaked across restart")
	}
	if _, n := loaded.GetAuditEvents(AuditFilter{Action: AuditAlarmAcknowledge, Success: &yes}); n != 1 {
		t.Fatal("lost audit after restart")
	}
}

func TestAlarmEpisodeConcurrentAcknowledgmentAndRetention(t *testing.T) {
	s, now := episodeFixture(t)
	obj := alarmObject{VMUUID: "fixture-uuid"}
	rows, _ := s.objectAlarms(obj)
	id := rows[0].ID
	var wg sync.WaitGroup
	results := make(chan bool, 8)
	for range 8 {
		wg.Go(func() {
			_, ok := s.acknowledgeAlarm(obj, id, "operator")
			results <- ok
			s.objectAlarms(obj)
		})
	}
	wg.Wait()
	close(results)
	accepted := 0
	for ok := range results {
		if ok {
			accepted++
		}
	}
	if accepted != 1 || rows[0].AckAt != nil {
		t.Fatal("acknowledgment was not isolated")
	}
	v := s.vms["fixture-host"][0]
	for i := range maxEndedAlarms + 1 {
		v.State = models.VMRunning
		s.evaluateResourceAlarms(now.Add(time.Duration(i) * time.Millisecond))
		v.State = models.VMStopped
		s.evaluateResourceAlarms(now.Add(time.Duration(i) * time.Millisecond))
	}
	rows, _ = s.objectAlarms(obj)
	if len(rows) != maxEndedAlarms+1 || rows[0].EndedAt != nil || rows[len(rows)-1].ID == id {
		t.Fatal("incorrect retention")
	}
}

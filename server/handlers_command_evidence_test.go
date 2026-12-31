package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kvm-center/internal/models"
)

func TestCommandEvidence(t *testing.T) {
	const id = "Case+7 /?#"
	const path = "/api/admin/command-log/evidence?request_id="
	const report = `{"request_id":"Case+7 /?#","outcome":"unknown","message":"private message","dispatch":{"durable":true,"worker_returned":false,"cancellation_requested":true,"target_admission_closed":true,"unresolved_admissions":1,"power_dispatch_drained":false,"scope":"private detail"}}`
	endpoint := path + url.QueryEscape(id)
	for _, tc := range []struct {
		name, scope, method, path, reply string
		status, calls                    int
	}{
		{"limited", "vm.view", "GET", endpoint, report, 403, 0},
		{"method", "user.manage", "POST", endpoint, report, 405, 0},
		{"missing", "user.manage", "GET", path, report, 400, 0},
		{"unknown", "user.manage", "GET", path + "another", report, 404, 0},
		{"wrong request", "user.manage", "GET", endpoint, strings.Replace(report, id, "different", 1), 502, 1},
		{"partial", "user.manage", "GET", endpoint, strings.Replace(report, `"worker_returned":false,`, "", 1), 502, 1},
		{"contradiction", "user.manage", "GET", endpoint, strings.Replace(report, `"power_dispatch_drained":false`, `"power_dispatch_drained":true`, 1), 502, 1},
		{"no record", "user.manage", "GET", endpoint, "", 502, 1},
		{"legacy", "user.manage", "GET", endpoint, `{"request_id":"Case+7 /?#","outcome":"success"}`, 200, 1},
		{"retained", "user.manage", "GET", endpoint, report, 200, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, do := scopedTokenClient(t, tc.scope)
			var calls atomic.Int32
			a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "GET" || r.URL.Path != "/command-outcome" || r.URL.Query().Get("request_id") != id {
					t.Errorf("wrong lookup %s %s", r.Method, r.URL)
				}
				if tc.reply == "" {
					http.Error(w, "private", 404)
					return
				}
				w.Write([]byte(tc.reply))
			}))
			defer a.Close()
			addr := strings.TrimPrefix(a.URL, "http://")
			s.mu.Lock()
			s.hosts["owner"] = &models.Host{ID: "owner", IP: strings.Split(addr, ":")[0], AgentPort: intFromAddr(addr), LastSeen: time.Now()}
			s.mu.Unlock()
			s.commandLog.Record(&models.CommandLogEntry{RequestID: id, ActorID: "u1", Action: "START", HostID: "owner", Outcome: "failed", SubmittedAt: time.Now()})
			before := s.commandLog.List(1)
			w := do(tc.method, tc.path+"&host_id=other", "")
			if w.Code != tc.status || int(calls.Load()) != tc.calls || strings.Contains(w.Body.String(), "private") {
				t.Fatalf("got %d, %d calls, %s", w.Code, calls.Load(), w.Body)
			}
			if !reflect.DeepEqual(before, s.commandLog.List(1)) {
				t.Fatal("inspection changed task")
			}
			if w.Code == 200 {
				var got struct {
					RequestID string `json:"request_id"`
					HostID    string `json:"host_id"`
					Outcome   string
					Dispatch  map[string]any
				}
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.RequestID != id || got.HostID != "owner" || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal(w.Body.String())
				}
				if tc.name == "legacy" {
					if got.Dispatch != nil || got.Outcome != "success" {
						t.Fatal(w.Body.String())
					}
				} else if got.Outcome != "unknown" || got.Dispatch["worker_returned"] != false || got.Dispatch["cancellation_requested"] != true || got.Dispatch["unresolved_admissions"] != float64(1) {
					t.Fatal(w.Body.String())
				}
			}
		})
	}
}

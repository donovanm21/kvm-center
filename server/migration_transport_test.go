package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// The SSH way does not check host keys unless that is turned on, so the audit
// log and the record must say which way a migration took.
func TestMigrationTransportIsRecorded(t *testing.T) {
	for _, way := range []string{"request", "documented empty value", "chosen", "drain"} {
		for _, enrolled := range []bool{true, false} {
			t.Run(way+" "+strconv.FormatBool(enrolled), func(t *testing.T) {
				s, u, _ := affinityStore(t)
				agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(`{"success":true,"active":false}`))
				}))
				t.Cleanup(agent.Close)
				_, port, _ := net.SplitHostPort(strings.TrimPrefix(agent.URL, "http://"))
				s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
				want := "ssh"
				if enrolled {
					want = "tls"
					for _, id := range []string{"source", "target"} {
						s.recordHypervisorCert(&models.HypervisorCert{HostID: id, Fingerprint: id, IssuedAt: time.Now(), NotAfter: time.Now().Add(time.Hour)})
					}
				}
				if way == "drain" {
					drainHost(t.Context(), s, "source", "live", func() bool { return true })
				} else {
					req := affinityRequest(s.hosts["target"].IP)
					switch way {
					case "chosen":
						want = "ssh"
						req.Params["migration_transport"] = want
					case "documented empty value":
						req.Params["migration_transport"] = ""
					}
					if w := migrationRequest(s, u, req); w.Code != http.StatusOK {
						t.Fatal(w.Code, w.Body)
					}
				}
				events, _ := s.GetAuditEvents(AuditFilter{Action: AuditMigrationStart})
				started := 0
				for _, e := range events {
					if e.Detail["mode"] == "" {
						continue // a VM that the drain leaves, or a warning
					}
					started++
					if e.Detail["transport"] != want {
						t.Errorf("audit log: %v, want transport %s", e.Detail, want)
					}
				}
				if started != 1 {
					t.Errorf("%d migrations in the audit log", started)
				}
				if records := s.GetMigrations(); len(records) != 1 || records[0].Transport != want {
					t.Errorf("record: %+v, want transport %s", records, want)
				}
			})
		}
	}
}

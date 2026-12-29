package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// The source agent hands the grant to the destination agent, whose port only
// the server knows.
func TestMigrationNamesThePortOfTheDestinationAgent(t *testing.T) {
	old := serverGrantSigner
	defer func() { serverGrantSigner = old }()
	var err error
	if serverGrantSigner, err = EnsureGrantSigner(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	for _, way := range []string{"request", "drain", "request over SSH", "drain over SSH"} {
		t.Run(way, func(t *testing.T) {
			s, u, _ := affinityStore(t)
			got := make(chan models.CommandRequest, 1)
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/command" {
					var c models.CommandRequest
					_ = json.NewDecoder(r.Body).Decode(&c)
					got <- c
				}
				_, _ = w.Write([]byte(`{"success":true,"active":false}`))
			}))
			t.Cleanup(agent.Close)
			_, port, _ := net.SplitHostPort(strings.TrimPrefix(agent.URL, "http://"))
			s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
			s.hosts["target"].AgentPort = 9444
			ssh := strings.HasSuffix(way, "SSH")
			if strings.HasPrefix(way, "request") {
				req := affinityRequest(s.hosts["target"].IP)
				if req.Params["migration_transport"] = "tls"; ssh {
					req.Params["migration_transport"] = "ssh"
				}
				if w := migrationRequest(s, u, req); w.Code != 200 {
					t.Fatal(w.Code, w.Body)
				}
			} else {
				for _, id := range []string{"source", "target"} {
					if ssh {
						break // without certificates
					}
					s.recordHypervisorCert(&models.HypervisorCert{HostID: id, Fingerprint: id, IssuedAt: time.Now(), NotAfter: time.Now().Add(time.Hour)})
				}
				if err := drainOneVM(context.Background(), s, "source", s.vms["source"][0], s.hosts["target"], "live"); err != nil {
					t.Fatal(err)
				}
			}
			c := <-got
			if (c.Params["migration_transport"] == "ssh") != ssh || c.Params["grant"] == "" || c.Params["destination_agent_port"] != "9444" {
				t.Errorf("sent %v", c.Params)
			}
		})
	}
}

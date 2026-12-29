package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

func TestGrantGoesToThePortOfTheDestinationAgent(t *testing.T) {
	asked := ""
	dest := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { asked = r.URL.Path }))
	defer dest.Close()
	host, port, err := net.SplitHostPort(strings.TrimPrefix(dest.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	req := models.CommandRequest{Params: map[string]string{"destination": host, "destination_agent_port": port}}
	if err := forwardGrantToDest(grantAddress(req), "grant"); err != nil || asked != "/prepare-grant" {
		t.Fatalf("asked %q: %v", asked, err)
	}
	delete(req.Params, "destination_agent_port")
	if got := grantAddress(req); got != host+":8081" {
		t.Errorf("without a port from the server: %s", got)
	}
	req.Params["destination"] = "2001:db8::1"
	if got := grantAddress(req); got != "[2001:db8::1]:8081" {
		t.Errorf("IPv6: %s", got)
	}
}

package main

import (
	"fmt"
	"net/http"
)

// Upstream credentials belong to the server-to-agent leg. An agent rejection
// must not impersonate a browser session failure or a user permission denial.
// Keep both boundaries intact: the caller still receives an unsuccessful 502.
func agentReadAuthenticationError(w http.ResponseWriter, status int) bool {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return false
	}
	if status == http.StatusForbidden {
		// The agent refuses a bad signature with 401 and a folder with 403.
		writeError(w, http.StatusBadGateway, "agent rejected the server request: this folder is not in a storage pool or another location that the agent allows")
		return true
	}
	writeError(w, http.StatusBadGateway, fmt.Sprintf("agent rejected the server request (upstream %d); check the server-to-agent connection", status))
	return true
}

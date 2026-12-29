package main

import (
	"encoding/json"
	"log"
	"net/http"
)

// POST /api/client-error: the web UI reports a page that stopped rendering, so
// that the reason is in the server log. For signed-in users (authMiddleware).
func handleClientError() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		var req struct {
			Message        string `json:"message"`
			Stack          string `json:"stack"`
			ComponentStack string `json:"component_stack"`
			URL            string `json:"url"`
			UserAgent      string `json:"user_agent"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json")
			return
		}
		user := ""
		if u := userFromRequest(r); u != nil {
			user = u.Username
		}
		// Quoted and cut: the text comes from the browser and must stay one line.
		cut := func(s string, n int) string { return s[:min(len(s), n)] }
		log.Printf("web UI error: user=%q url=%q message=%q browser=%q components=%q stack=%q",
			user, cut(req.URL, 500), cut(req.Message, 1000), cut(req.UserAgent, 300),
			cut(req.ComponentStack, 1500), cut(req.Stack, 1500))
		w.WriteHeader(http.StatusNoContent)
	}
}

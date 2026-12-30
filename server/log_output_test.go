package main

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kvm-center/internal/logline"
)

// Anybody who reaches the server chooses the path of a request.
func TestARequestCannotForgeALogEntry(t *testing.T) {
	was, ok := log.Writer().(logline.Writer)
	if !ok {
		t.Fatalf("the log is written to a %T", log.Writer())
	}
	var out bytes.Buffer
	log.SetOutput(logline.Writer{W: &out})
	defer log.SetOutput(was)
	h := loggingMiddleware(http.NotFoundHandler())
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/x%0a2026/01/01%2000:00:00%20audit:%20actor=admin", nil))
	if lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n"); len(lines) != 2 || !strings.HasPrefix(lines[1], "\t") {
		t.Errorf("the log has %q", lines)
	}
}

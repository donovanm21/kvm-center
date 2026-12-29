package main

import (
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
)

type endlessText struct{ read int }

func (e *endlessText) Read(p []byte) (int, error) {
	if e.read > 8<<20 {
		return 0, io.EOF
	}
	for i := range p {
		p[i] = 'a'
	}
	e.read += len(p)
	return len(p), nil
}

func TestGrantRequestHasALimit(t *testing.T) {
	text := &endlessText{}
	w := httptest.NewRecorder()
	handlePrepareGrant(w, httptest.NewRequest("POST", "/prepare-grant", io.MultiReader(strings.NewReader(`{"grant":"`), text)))
	if w.Code != 400 || text.read > 2*maxGrantRequest {
		t.Errorf("status %d after %d bytes", w.Code, text.read)
	}
}

// A connection that never sends its request must not stay open for ever.
func TestAgentEndsSilentConnections(t *testing.T) {
	srv := commandServer("")
	if srv.ReadHeaderTimeout == 0 || srv.IdleTimeout == 0 || srv.ReadTimeout != 0 || srv.WriteTimeout != 0 {
		t.Fatalf("limits: header %s, idle %s, read %s, write %s", srv.ReadHeaderTimeout, srv.IdleTimeout, srv.ReadTimeout, srv.WriteTimeout)
	}
	srv.ReadHeaderTimeout = srv.ReadHeaderTimeout / 100
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	defer srv.Close()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "POST /prepare-grant HTTP/1.1\r\nHost: a\r\n")
	if _, err := io.ReadAll(c); err != nil {
		t.Fatal(err)
	}
}

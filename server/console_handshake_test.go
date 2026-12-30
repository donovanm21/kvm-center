package main

import (
	"bytes"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// One host must not be able to use all memory of the server.
func TestConsoleAnswerHasALimit(t *testing.T) {
	dial := func(answer string, more int64) (io.Reader, int64, error) {
		t.Helper()
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		sent := make(chan int64, 1)
		go func() {
			defer l.Close()
			c, err := l.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			_, _ = c.Read(make([]byte, 4096))
			_, _ = io.WriteString(c, answer)
			n, _ := io.CopyN(c, zeros{}, more)
			sent <- n
		}()
		conn, rw, err := dialWSClient(l.Addr().String(), "/ws/web", "binary")
		if err != nil {
			select {
			case n := <-sent:
				return nil, n, err
			case <-time.After(10 * time.Second):
				t.Fatal("the agent is still sending")
			}
		}
		t.Cleanup(func() { conn.Close() })
		return rw, 0, nil
	}
	const endless = 256 << 20
	for name, answer := range map[string]string{
		"a refusal":     "HTTP/1.1 401 Unauthorized\r\n\r\n",
		"a status line": "HTTP/1.1 ",
		"a header":      "HTTP/1.1 101 Switching Protocols\r\nX: ",
	} {
		if _, sent, err := dial(answer, endless); err == nil || sent == endless || len(err.Error()) > 4096 {
			t.Errorf("%s without an end: the agent could send %d bytes; %.100v", name, sent, err)
		}
	}
	if _, _, err := dial("HTTP/1.1 401 Unauthorized\r\n\r\nunauthorized: token expired\n", 0); err == nil || !strings.Contains(err.Error(), "token expired") {
		t.Errorf("a refusal: %v", err)
	}
	// The session itself has no limit.
	const picture = 256 << 10
	r, _, err := dial("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\n\r\n", picture)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, make([]byte, picture)) {
		t.Errorf("the session: %d bytes, %v", len(got), err)
	}
}

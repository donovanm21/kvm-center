package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"kvm-center/internal/models"
)

func loginEvents(names ...string) []*models.AuditEvent {
	var out []*models.AuditEvent
	for i, n := range names {
		out = append(out, &models.AuditEvent{ID: "e" + strconv.Itoa(i), At: time.Now(), ActorName: n, Action: "auth.login", Resource: "session"})
	}
	return out
}

func TestSyslogOverUDPSendsOneMessagePerEvent(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	events := loginEvents("anna", strings.Repeat("x", 90000), "carl")
	// The middle one has more text than fits in one datagram.
	events[1].Detail = map[string]string{}
	for i := range 40 {
		events[1].Detail["k"+strconv.Itoa(i)] = strings.Repeat("ä", 3000)
	}
	cfg := &models.AuditShipping{Type: "syslog", Endpoint: "udp://" + pc.LocalAddr().String(), SyslogAppName: "kvm center\n"}
	if err := shipAuditBatch(context.Background(), cfg, events); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 70000)
	for i, id := range []string{`id="e0"`, `id="e1"`, `id="e2"`} {
		_ = pc.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
		msg := string(buf[:n])
		if strings.Count(msg, "[kvmcenter@") != 1 || !strings.Contains(msg, id) || !strings.HasPrefix(msg, "<11>1 ") || !strings.Contains(msg, " kvmcenter - - [") {
			t.Fatalf("message %d is not one event with a valid header: %.200q", i, msg)
		}
	}
}

func TestSyslogOverTCPKeepsEachEventOnOneLine(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			got <- err.Error()
			return
		}
		b, _ := io.ReadAll(c)
		got <- string(b)
	}()
	cfg := &models.AuditShipping{Type: "syslog", Endpoint: "tcp://" + ln.Addr().String()}
	if err := shipAuditBatch(context.Background(), cfg, loginEvents("anna\nsecond \"line\"]\r\u0085", "carl")); err != nil {
		t.Fatal(err)
	}
	all := <-got
	lines := strings.Split(strings.TrimSuffix(all, "\n"), "\n")
	if len(lines) != 2 || strings.ContainsAny(all, "\r\u0085") {
		t.Fatalf("want one line for each of the 2 events, got %d: %q", len(lines), all)
	}
	if want := `actor_name="anna\\x0asecond \"line\"\]\\x0d\\x85"`; !strings.Contains(lines[0], want) {
		t.Fatalf("the name is not readable in the message: %q", lines[0])
	}
}

func TestLastAuditEventsAreShippedBeforeAStop(t *testing.T) {
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- string(b)
	}))
	defer srv.Close()
	s := NewStore(filepath.Join(t.TempDir(), "data.json"))
	t.Cleanup(func() { s.saveWG.Wait() })
	s.SetAuditShipping(&models.AuditShipping{Enabled: true, Type: "http", Endpoint: srv.URL, FlushSeconds: 3600})
	ctx, cancel := context.WithCancel(context.Background())
	s.startAuditShipper(ctx)
	s.AddAuditEvent(&models.AuditEvent{Action: "vm.stop", Resource: "vm/last"})
	cancel()
	wait, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if err := s.work.seal(wait); err != nil {
		t.Fatal(err)
	}
	select {
	case b := <-got:
		if !strings.Contains(b, "vm/last") {
			t.Fatalf("shipped %s", b)
		}
	default:
		t.Fatal("the event before the stop was not shipped")
	}
}

func TestDeliveryThatIsRedirectedIsNotASuccess(t *testing.T) {
	var bodies []string
	mux := http.NewServeMux()
	mux.HandleFunc("/new", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, r.Method+string(b))
	})
	mux.Handle("/moved/secret", http.RedirectHandler("/new", http.StatusMovedPermanently))
	mux.Handle("/kept/secret", http.RedirectHandler("/new", http.StatusPermanentRedirect))
	mux.Handle("/api/v2/write", http.RedirectHandler("/new", http.StatusFound))
	mux.HandleFunc("/broken/secret", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ev := &models.NotificationEvent{Type: "host.offline", Title: "t"}
	for _, path := range []string{"/moved/secret", "/broken/secret"} {
		for name, err := range map[string]error{
			"webhook": sendWebhook(&models.NotificationChannel{WebhookURL: srv.URL + path}, ev),
			"audit":   shipAuditBatch(context.Background(), &models.AuditShipping{Type: "http", Endpoint: srv.URL + path}, loginEvents("anna")),
		} {
			if err == nil {
				t.Errorf("%s to %s reports success", name, path)
			} else if strings.Contains(err.Error(), "secret") {
				t.Errorf("%s: the error shows the whole address: %v", name, err)
			}
		}
	}
	if err := pushToInflux(&models.MetricsConfig{URL: srv.URL, Org: "o", Bucket: "b"}, []metricSample{{Measurement: "m", Fields: map[string]any{"v": 1.0}, Timestamp: time.Now()}}); err == nil {
		t.Error("metrics that were redirected count as written")
	}
	if len(bodies) != 0 {
		t.Fatalf("the redirect was followed: %q", bodies)
	}
	if err := sendWebhook(&models.NotificationChannel{WebhookURL: srv.URL + "/kept/secret"}, ev); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 || !strings.HasPrefix(bodies[0], "POST{") {
		t.Fatalf("a redirect that keeps the content delivered %q", bodies)
	}
}

func TestSMTPServerThatDoesNotAnswerIsGivenUp(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	old := smtpTimeout
	smtpTimeout = 200 * time.Millisecond
	defer func() { smtpTimeout = old }()
	done := make(chan error, 1)
	go func() {
		done <- sendEmail(&models.NotificationConfig{SMTPHost: "127.0.0.1", SMTPPort: ln.Addr().(*net.TCPAddr).Port, SMTPFrom: "a@example.org"},
			&models.NotificationChannel{EmailTo: "b@example.org"}, &models.NotificationEvent{Title: "t"})
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("reported as sent")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting for the server")
	}
}

func TestEmailIsAValidMessage(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type mailSeen struct{ from, to, data string }
	seen := make(chan mailSeen, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var m mailSeen
		say := func(s string) { _, _ = io.WriteString(c, s+"\r\n") }
		say("220 test")
		for sc := bufio.NewReader(c); ; {
			line, err := sc.ReadString('\n')
			if err != nil {
				return
			}
			switch cmd := strings.TrimSpace(line); {
			case strings.HasPrefix(cmd, "MAIL FROM:"):
				// A real server refuses anything but one bare address.
				m.from = strings.Fields(strings.TrimPrefix(cmd, "MAIL FROM:"))[0]
				if strings.Count(cmd, "<") != 1 {
					say("501 5.1.7 bad sender address syntax")
					continue
				}
				say("250 ok")
			case strings.HasPrefix(cmd, "RCPT TO:"):
				m.to += strings.TrimPrefix(cmd, "RCPT TO:")
				say("250 ok")
			case cmd == "DATA":
				say("354 go")
				for {
					l, err := sc.ReadString('\n')
					if err != nil || l == ".\r\n" {
						break
					}
					m.data += l
				}
				say("250 ok")
				seen <- m
				return // no answer to QUIT
			default:
				say("250 ok")
			}
		}
	}()
	title := "Host höst is offline — check it\r\nBcc: x@example.org"
	if err := sendEmail(&models.NotificationConfig{SMTPHost: "127.0.0.1", SMTPPort: ln.Addr().(*net.TCPAddr).Port, SMTPFrom: "KVM Center <kvm@example.org>"},
		&models.NotificationChannel{EmailTo: "Ops <ops@example.org>, b@example.org"}, &models.NotificationEvent{Title: title, Severity: "warning", Message: "body"}); err != nil {
		t.Fatal(err)
	}
	m := <-seen
	if m.from != "<kvm@example.org>" || m.to != "<ops@example.org><b@example.org>" {
		t.Fatalf("envelope from %s to %s", m.from, m.to)
	}
	msg, err := mail.ReadMessage(strings.NewReader(m.data))
	if err != nil {
		t.Fatal(err)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil || subject != "[WARNING] "+title || msg.Header.Get("Bcc") != "" {
		t.Fatalf("subject %q (%v), headers %v", subject, err, msg.Header)
	}
	if _, err := msg.Header.Date(); err != nil {
		t.Fatalf("date: %v", err)
	}
}

// Discord refuses the whole message when one part is longer than its limit.
func TestDiscordMessageStaysWithinItsLimits(t *testing.T) {
	long := strings.Repeat("ö", 9000)
	detail := map[string]string{"error": long}
	for i := range 40 {
		detail["k"+strconv.Itoa(i)] = "v"
	}
	b, err := discordPayload(&models.NotificationEvent{Type: "migration.failed", Severity: "critical", Title: long, Message: long, Resource: "vm/a", Detail: detail})
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Embeds []struct {
			Title, Description string
			Fields             []struct{ Name, Value string }
		}
	}
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	e, total := p.Embeds[0], 0
	n := utf8.RuneCountInString
	for _, f := range e.Fields {
		if f.Name == "" || f.Value == "" || n(f.Name) > 256 || n(f.Value) > 1024 {
			t.Errorf("field %.20q has %d characters", f.Name, n(f.Value))
		}
		total += n(f.Name) + n(f.Value)
	}
	total += n(e.Title) + n(e.Description) + 100 // footer
	if n(e.Title) > 256 || n(e.Description) > 4096 || len(e.Fields) > 25 || total > 6000 {
		t.Fatalf("title %d, description %d, fields %d, total %d", n(e.Title), n(e.Description), len(e.Fields), total)
	}
}

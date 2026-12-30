package main

// Discord Gateway client tests (v5.52.0).
//
// All tests run against an in-process httptest server playing the
// gateway's role; no real network. The handler closures capture the
// shape of each request and the canned response so individual cases
// can assert on specific verbs / paths / headers without spinning up
// a full mock server per test.

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// gwStub is a tiny in-process gateway useful as a router-style
// httptest backend. Each path returns whatever the handler stuffed
// into it; tests can read recorded values to confirm the client
// sent the right thing.
type gwStub struct {
	*httptest.Server
	mux       *http.ServeMux
	pairCalls int32
	pollCalls int32
	hzCalls   int32
	sendCalls int32
}

func newGwStub() *gwStub {
	mux := http.NewServeMux()
	s := &gwStub{mux: mux}
	s.Server = httptest.NewTLSServer(mux)
	return s
}

// configure points the store's discordGateway at this stub's URL.
// Returns the populated config so the test can mutate further.
func (g *gwStub) wire(t *testing.T, store *Store) *models.DiscordGateway {
	t.Helper()
	// httptest URL looks like https://127.0.0.1:NNNN — peel into the
	// host/port the dgEndpoint helper expects.
	u := g.URL
	u = strings.TrimPrefix(u, "https://")
	u = strings.TrimPrefix(u, "http://")
	parts := strings.Split(u, ":")
	if len(parts) != 2 {
		t.Fatalf("bad stub URL: %s", g.URL)
	}
	cfg := &models.DiscordGateway{
		Enabled:   true,
		Host:      parts[0],
		Port:      atoi(parts[1]),
		TLS:       strings.HasPrefix(g.URL, "https"),
		VerifyTLS: false, // stub uses self-signed
	}
	store.SetDiscordGateway(cfg)
	store.saveWG.Wait() // the save reads what tests write to cfg
	return cfg
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

// ── tests ────────────────────────────────────────────────────────

func TestDG_PairRequest_StoresRegistrationID(t *testing.T) {
	stub := newGwStub()
	defer stub.Close()
	stub.mux.HandleFunc("/pair/request", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&stub.pairCalls, 1)
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["source_kind"] != "kvm-center" {
			t.Errorf("source_kind: got %q", body["source_kind"])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"reg_xyz","status":"pending"}`))
	})

	store := newTestStore(t)
	stub.wire(t, store)

	c := newGatewayClient(store)
	if err := c.pairRequest(context.Background(), map[string]string{"source_kind": "kvm-center"}); err != nil {
		t.Fatal(err)
	}
	got := store.discordGatewaySnapshot()
	if got.RegistrationID != "reg_xyz" {
		t.Errorf("RegistrationID: got %q", got.RegistrationID)
	}
	if got.Status != dgStatusPending {
		t.Errorf("Status: got %q", got.Status)
	}
}

func TestDG_PollStatus_PendingReturnsPending(t *testing.T) {
	stub := newGwStub()
	defer stub.Close()
	stub.mux.HandleFunc("/pair/status/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"reg_xyz","status":"pending"}`))
	})

	store := newTestStore(t)
	stub.wire(t, store)
	store.patchDiscordGateway(func(g *models.DiscordGateway) {
		g.RegistrationID = "reg_xyz"
		g.Status = dgStatusPending
	})
	c := newGatewayClient(store)
	got, err := c.pollStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != dgStatusPending {
		t.Errorf("status: got %q", got)
	}
}

func TestDG_PollStatus_ApprovedCapturesToken(t *testing.T) {
	stub := newGwStub()
	defer stub.Close()
	stub.mux.HandleFunc("/pair/status/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"reg_xyz","status":"approved","webhook_id":"kvmc-prod","token":"tok_secret"}`))
	})
	store := newTestStore(t)
	stub.wire(t, store)
	store.patchDiscordGateway(func(g *models.DiscordGateway) {
		g.RegistrationID = "reg_xyz"
		g.Status = dgStatusPending
	})
	c := newGatewayClient(store)
	if _, err := c.pollStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := store.discordGatewaySnapshot()
	if got.WebhookID != "kvmc-prod" || got.Token != "tok_secret" {
		t.Errorf("creds not captured: %+v", got)
	}
	if got.Status != dgStatusApproved {
		t.Errorf("status: got %q", got.Status)
	}
}

func TestDG_PollStatus_404FlipsToRevoked(t *testing.T) {
	stub := newGwStub()
	defer stub.Close()
	stub.mux.HandleFunc("/pair/status/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	store := newTestStore(t)
	stub.wire(t, store)
	store.patchDiscordGateway(func(g *models.DiscordGateway) {
		g.RegistrationID = "reg_gone"
		g.Status = dgStatusPending
	})
	c := newGatewayClient(store)
	if _, err := c.pollStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := store.discordGatewaySnapshot().Status; got != dgStatusRevoked {
		t.Errorf("status: got %q want revoked", got)
	}
}

func TestDG_Healthz_503MarksConnecting(t *testing.T) {
	stub := newGwStub()
	defer stub.Close()
	stub.mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"ok":false,"discord_ready":false}`))
	})
	store := newTestStore(t)
	stub.wire(t, store)
	c := newGatewayClient(store)
	ok, ready, _ := c.healthz(context.Background())
	if ok || ready {
		t.Errorf("expected ok=false ready=false, got ok=%v ready=%v", ok, ready)
	}
}

func TestDG_Healthz_200MarksHealthy(t *testing.T) {
	stub := newGwStub()
	defer stub.Close()
	stub.mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"discord_ready":true,"uptime_seconds":42}`))
	})
	store := newTestStore(t)
	stub.wire(t, store)
	c := newGatewayClient(store)
	ok, ready, err := c.healthz(context.Background())
	if err != nil || !ok || !ready {
		t.Errorf("ok=%v ready=%v err=%v", ok, ready, err)
	}
}

func TestDG_SendCard_204Success(t *testing.T) {
	stub := newGwStub()
	defer stub.Close()
	stub.mux.HandleFunc("/webhook/", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&stub.sendCalls, 1)
		if got := r.Header.Get("Authorization"); got != "Bearer tok_secret" {
			t.Errorf("auth header: got %q", got)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	store := newTestStore(t)
	stub.wire(t, store)
	store.patchDiscordGateway(func(g *models.DiscordGateway) {
		g.WebhookID = "kvmc-prod"
		g.Token = "tok_secret"
		g.Status = dgStatusHealthy
	})
	c := newGatewayClient(store)
	ok, err := c.sendCard(context.Background(), dgCard{Title: "hi"})
	if !ok || err != nil {
		t.Errorf("send: ok=%v err=%v", ok, err)
	}
	if atomic.LoadInt32(&stub.sendCalls) != 1 {
		t.Errorf("expected 1 send, got %d", stub.sendCalls)
	}
}

func TestDG_SendCard_401MarksRevoked(t *testing.T) {
	stub := newGwStub()
	defer stub.Close()
	stub.mux.HandleFunc("/webhook/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	store := newTestStore(t)
	stub.wire(t, store)
	store.patchDiscordGateway(func(g *models.DiscordGateway) {
		g.WebhookID = "kvmc-prod"
		g.Token = "wrong"
		g.Status = dgStatusHealthy
	})
	c := newGatewayClient(store)
	ok, err := c.sendCard(context.Background(), dgCard{Title: "hi"})
	if ok || err == nil {
		t.Error("expected error on 401")
	}
	if got := store.discordGatewaySnapshot().Status; got != dgStatusRevoked {
		t.Errorf("status after 401: got %q want revoked", got)
	}
}

func TestDG_SendCard_424LogsAndDoesNotRevoke(t *testing.T) {
	stub := newGwStub()
	defer stub.Close()
	stub.mux.HandleFunc("/webhook/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusFailedDependency)
	})
	store := newTestStore(t)
	stub.wire(t, store)
	store.patchDiscordGateway(func(g *models.DiscordGateway) {
		g.WebhookID = "kvmc-prod"
		g.Token = "tok"
		g.Status = dgStatusHealthy
	})
	c := newGatewayClient(store)
	ok, err := c.sendCard(context.Background(), dgCard{Title: "hi"})
	if ok || err == nil {
		t.Error("expected 424 to be reported as error")
	}
	// 424 is a gateway-config issue, not a kvm-center auth problem;
	// status must stay healthy so the next send retries naturally.
	if got := store.discordGatewaySnapshot().Status; got != dgStatusHealthy {
		t.Errorf("status after 424: got %q want healthy", got)
	}
}

func TestDG_PutHandler_FlipsToSavingAndKicksPair(t *testing.T) {
	stub := newGwStub()
	defer stub.Close()
	pairFired := make(chan struct{}, 1)
	stub.mux.HandleFunc("/pair/request", func(w http.ResponseWriter, _ *http.Request) {
		select {
		case pairFired <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"reg_p","status":"pending"}`))
	})
	store := newTestStore(t)

	host := strings.TrimPrefix(stub.URL, "https://")
	parts := strings.Split(host, ":")
	body := `{"enabled":true,"host":"` + parts[0] + `","port":` + parts[1] + `,"tls":true,"verify_tls":false}`

	r := httptestPut("/api/settings/discord-gateway", body)
	w := httptestRecorder()
	handleDiscordGatewayPut(store)(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT status: %d", w.Code)
	}

	select {
	case <-pairFired:
	case <-time.After(2 * time.Second):
		t.Fatal("pair-request was not fired by PUT handler")
	}

	// `go runPairRequest` is a non-saveWG goroutine: after pairFired
	// arrives the stub has replied but the goroutine still needs to
	// decode the response and call patchDiscordGateway → AsyncSave.
	// Wait for that side-effect (RegistrationID populated) before the
	// test exits — otherwise the AsyncSave fires after t.Cleanup runs
	// saveWG.Wait and races RemoveAll on t.TempDir.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := store.discordGatewaySnapshot(); got != nil && got.RegistrationID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The worker starts its save after it has set the ID.
	if err := store.work.seal(t.Context()); err != nil {
		t.Fatal(err)
	}

	got := store.discordGatewaySnapshot()
	if got == nil || !got.Enabled {
		t.Errorf("config not persisted: %+v", got)
	}
}

// ── audit firehose (v5.53.0) ─────────────────────────────────────

func TestDG_AuditFirehose_RespectsToggle(t *testing.T) {
	store := newTestStore(t)
	store.discordGwQueue = make(chan *models.NotificationEvent, 4)
	defer close(store.discordGwQueue)

	// Toggle off → should drop on the floor.
	store.SetDiscordGateway(&models.DiscordGateway{Enabled: true, Status: dgStatusHealthy})
	store.maybeShipAuditToDiscord(&models.AuditEvent{Action: "vm.create", Success: true})
	if got := len(store.discordGwQueue); got != 0 {
		t.Errorf("toggle off: queue should be empty, got %d", got)
	}

	// Toggle on, failed-only → success event should drop, fail should pass.
	store.SetDiscordGateway(&models.DiscordGateway{Enabled: true, Status: dgStatusHealthy, ShipAuditEvents: true, ShipAuditFailedOnly: true})
	store.maybeShipAuditToDiscord(&models.AuditEvent{Action: "vm.create", Success: true})
	if got := len(store.discordGwQueue); got != 0 {
		t.Errorf("failed-only + success: queue should be empty, got %d", got)
	}
	store.maybeShipAuditToDiscord(&models.AuditEvent{Action: "vm.delete", Success: false, Error: "boom"})
	if got := len(store.discordGwQueue); got != 1 {
		t.Errorf("failed-only + fail: expected 1 in queue, got %d", got)
	}
	<-store.discordGwQueue // drain

	// Toggle on, all events → success and fail both ship.
	store.SetDiscordGateway(&models.DiscordGateway{Enabled: true, Status: dgStatusHealthy, ShipAuditEvents: true, ShipAuditFailedOnly: false})
	store.maybeShipAuditToDiscord(&models.AuditEvent{Action: "vm.create", Success: true})
	store.maybeShipAuditToDiscord(&models.AuditEvent{Action: "vm.delete", Success: false})
	if got := len(store.discordGwQueue); got != 2 {
		t.Errorf("all events: expected 2 in queue, got %d", got)
	}
}

func TestDG_AuditToNotification_SeverityAndShape(t *testing.T) {
	ev := &models.AuditEvent{
		Action:    "vm.delete",
		Resource:  "vm/abc-123",
		ActorName: "alice",
		ActorIP:   "10.0.0.5",
		Success:   false,
		Error:     "permission denied",
		Detail:    map[string]string{"via": "token:xyz", "scope": "vm.delete"},
	}
	n := auditToNotification(ev)
	if n.Severity != "warn" {
		t.Errorf("severity: got %q want warn", n.Severity)
	}
	if n.Type != "audit.vm.delete" {
		t.Errorf("type: got %q", n.Type)
	}
	if n.Resource != "vm/abc-123" {
		t.Errorf("resource: got %q", n.Resource)
	}
	if !strings.Contains(n.Message, "alice") || !strings.Contains(n.Message, "permission denied") {
		t.Errorf("message missing actor/error: %q", n.Message)
	}
	// "via" should be filtered out, "scope" should land in detail.
	if _, ok := n.Detail["via"]; ok {
		t.Error("'via' should be excluded from card detail")
	}
	if n.Detail["scope"] != "vm.delete" {
		t.Errorf("scope detail not preserved: %v", n.Detail)
	}
}

// ── small httptest helpers ───────────────────────────────────────

func httptestPut(path, body string) *http.Request {
	r, _ := http.NewRequest(http.MethodPut, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	// authMiddleware is bypassed in this unit test — handler reads
	// userFromRequest only for audit attribution, which tolerates nil.
	return r
}

func httptestRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }

// The operator learns why pairing failed, and a gateway without a pairing
// never looks healthy.
func TestDG_FailedPairingSaysWhy(t *testing.T) {
	for name, answer := range map[string]struct {
		code int
		body string
	}{
		"refused":       {http.StatusTooManyRequests, "too many pending pairings"},
		"not a gateway": {http.StatusCreated, "<html>"},
		"no id":         {http.StatusCreated, "{}"},
	} {
		t.Run(name, func(t *testing.T) {
			stub := newGwStub()
			defer stub.Close()
			stub.mux.HandleFunc("/pair/request", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(answer.code)
				_, _ = w.Write([]byte(answer.body))
			})
			stub.mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"ok":true,"discord_ready":true}`))
			})
			store := newTestStore(t)
			cfg := stub.wire(t, store)
			cfg.Status = dgStatusSaving
			c := newGatewayClient(store)
			if err := c.pairRequest(context.Background(), nil); err == nil {
				t.Fatal("no error")
			}
			got := store.discordGatewaySnapshot()
			if got.Status != dgStatusUnreachable || !strings.Contains(got.LastHealthError, "Re-pair") {
				t.Fatalf("status %q, reason %q", got.Status, got.LastHealthError)
			}
			if answer.code != http.StatusCreated && !strings.Contains(got.LastHealthError, answer.body) {
				t.Errorf("reason %q does not have the gateway's text", got.LastHealthError)
			}
			c.checkHealth(context.Background(), got, 0)
			if now := store.discordGatewaySnapshot(); now.Status != dgStatusUnreachable || now.LastHealthError != got.LastHealthError {
				t.Fatalf("after a health check: status %q, reason %q", now.Status, now.LastHealthError)
			}
		})
	}
}

func TestDG_HostMustBeAPlainAddress(t *testing.T) {
	for host, want := range map[string]string{
		"gw.example.test": "https://gw.example.test:8443", "192.0.2.4": "https://192.0.2.4:8443",
		"2001:db8::4": "https://[2001:db8::4]:8443", "[2001:db8::4]": "https://[2001:db8::4]:8443",
		"https://gw.example.test": "", "gw.example.test:8443": "", "gw.example.test/x": "", "user@gw": "", "my gateway": "", "gw%zz": "", "fe80::1%eth0": "",
	} {
		if err := checkGatewayHost(host); (err == nil) != (want != "") {
			t.Errorf("%q: %v", host, err)
		}
		if got := dgEndpoint(&models.DiscordGateway{Host: host, Port: 8443, TLS: true}); want != "" && got != want {
			t.Errorf("%q became %s", host, got)
		}
	}
	store := newTestStore(t)
	for _, handler := range []http.HandlerFunc{handleDiscordGatewayPut(store), handleDiscordGatewayPair(store)} {
		w := httptestRecorder()
		handler(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"enabled":true,"host":"https://gw.example.test","port":8443}`)))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "without https://") || store.discordGatewaySnapshot() != nil {
			t.Errorf("%d %s", w.Code, w.Body)
		}
	}
	// A host that was saved before this check.
	store.SetDiscordGateway(&models.DiscordGateway{Enabled: true, Host: "my gateway", Port: 8443, TLS: true, Status: dgStatusSaving})
	if err := newGatewayClient(store).pairRequest(t.Context(), nil); err == nil || store.discordGatewaySnapshot().Status != dgStatusUnreachable {
		t.Errorf("%v, status %q", err, store.discordGatewaySnapshot().Status)
	}
}

func TestOIDCAddressThatCannotBeUsed(t *testing.T) {
	const bad = "https://sso.example.test:port"
	if _, _, _, err := resolveEndpoints(&models.IdentityProvider{Issuer: bad}); err == nil {
		t.Error("discovery: no error")
	}
	if _, err := fetchUserinfo(bad, "x"); err == nil {
		t.Error("userinfo: no error")
	}
}

// An answer belongs to the gateway that was asked.
func TestDG_LateAnswerDoesNotTouchAnotherGateway(t *testing.T) {
	stub := newGwStub()
	defer stub.Close()
	store := newTestStore(t)
	next := models.DiscordGateway{Enabled: true, Host: "192.0.2.9", Port: 8090, TLS: true, Status: dgStatusPending, RegistrationID: "reg_new"}
	answer := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			cp := next
			store.SetDiscordGateway(&cp) // the operator saves meanwhile
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		}
	}
	stub.mux.HandleFunc("/pair/request", answer(http.StatusCreated, `{"id":"reg_old"}`))
	stub.mux.HandleFunc("/pair/status/reg_old", answer(http.StatusOK, `{"status":"approved","webhook_id":"w","token":"old-token"}`))
	stub.mux.HandleFunc("/healthz", answer(http.StatusOK, `{"ok":true,"discord_ready":true}`))
	stub.mux.HandleFunc("/webhook/w", answer(http.StatusUnauthorized, ""))
	c, ctx := newGatewayClient(store), context.Background()
	for name, step := range map[string]struct {
		set func(*models.DiscordGateway)
		run func()
	}{
		"pair":   {func(g *models.DiscordGateway) { g.Status = dgStatusSaving }, func() { _ = c.pairRequest(ctx, nil) }},
		"poll":   {func(g *models.DiscordGateway) { g.Status, g.RegistrationID = dgStatusPending, "reg_old" }, func() { _, _ = c.pollStatus(ctx) }},
		"health": {func(g *models.DiscordGateway) { g.Status, g.Token = dgStatusHealthy, "t" }, func() { c.checkHealth(ctx, store.discordGatewaySnapshot(), 0) }},
		"send":   {func(g *models.DiscordGateway) { g.Status, g.Token, g.WebhookID = dgStatusHealthy, "t", "w" }, func() { _, _ = c.sendCard(ctx, dgCard{}) }},
	} {
		stub.wire(t, store)
		store.patchDiscordGateway(step.set)
		step.run()
		if got := store.discordGatewaySnapshot(); *got != next {
			t.Errorf("%s: the new gateway became %+v", name, *got)
		}
	}
}

func TestDG_ApprovedWithoutTokenIsNotPaired(t *testing.T) {
	stub := newGwStub()
	defer stub.Close()
	stub.mux.HandleFunc("/pair/status/r", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"approved"}`))
	})
	store := newTestStore(t)
	cfg := stub.wire(t, store)
	cfg.Status, cfg.RegistrationID = dgStatusPending, "r"
	if _, err := newGatewayClient(store).pollStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := store.discordGatewaySnapshot(); got.Status != dgStatusRevoked || got.LastHealthError == "" {
		t.Fatalf("status %q, reason %q", got.Status, got.LastHealthError)
	}
}

func TestDG_ConnectionsAreClosed(t *testing.T) {
	var open atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) })
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		switch s {
		case http.StateNew:
			open.Add(1)
		case http.StateClosed:
			open.Add(-1)
		}
	}
	srv.StartTLS()
	defer srv.Close()
	store := newTestStore(t)
	(&gwStub{Server: srv}).wire(t, store)
	for range 5 {
		if _, _, err := newGatewayClient(store).healthz(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for range 100 {
		if open.Load() == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%d of 5 connections stay open", open.Load())
}

// Settings > Notifications has a test button on every channel, also on the one
// that goes through the gateway.
func TestDG_TestOfAChannel(t *testing.T) {
	stub := newGwStub()
	defer stub.Close()
	stub.mux.HandleFunc("/webhook/", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&stub.sendCalls, 1)
		w.WriteHeader(http.StatusNoContent)
	})
	store := newTestStore(t)
	store.SetNotifications(&models.NotificationConfig{Channels: []*models.NotificationChannel{{ID: "ch_1", Name: "Team", Kind: "discord-gateway", Enabled: true}}})
	stub.wire(t, store)
	press := func(status string) (int, string) {
		store.patchDiscordGateway(func(g *models.DiscordGateway) { g.WebhookID, g.Token, g.Status = "kvmc", "tok_secret", status })
		rec := httptest.NewRecorder()
		handleNotificationTest(store)(rec, httptest.NewRequest(http.MethodPost, "/api/settings/notifications/test", strings.NewReader(`{"channel_id":"ch_1"}`)))
		return rec.Code, store.GetNotifications().Channels[0].LastSendError
	}
	if code, failed := press(dgStatusUnreachable); code != http.StatusBadGateway || !strings.Contains(failed, "not healthy") || atomic.LoadInt32(&stub.sendCalls) != 0 {
		t.Errorf("gateway unreachable: %d, %q, %d cards", code, failed, atomic.LoadInt32(&stub.sendCalls))
	}
	if code, failed := press(dgStatusHealthy); code != http.StatusOK || failed != "" || atomic.LoadInt32(&stub.sendCalls) != 1 {
		t.Errorf("gateway healthy: %d, %q, %d cards", code, failed, atomic.LoadInt32(&stub.sendCalls))
	}
}

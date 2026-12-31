package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"kvm-center/internal/models"
)

// Notifications (v5.4). Operators wire one or more channels (webhook
// or email) and toggle which event types fan out. A small worker
// reads from notifyQueue, fans each event to every enabled channel
// whose event type is on, and records the result on the channel for
// the UI to display.

const (
	notifyQueueSize = 256

	NotifyVMCrashed              = "vm.crashed"
	NotifyVMRecovered            = "vm.recovered"
	NotifyHostOffline            = "host.offline"
	NotifyHostRecovered          = "host.recovered"
	NotifyMigrationDone          = "migration.complete"
	NotifyMigrationFailed        = "migration.failed"
	NotifyTLSExpiring            = "tls.expiring"
	NotifyCAExpiring             = "ca.expiring"
	NotifyHypervisorCertExpiring = "hypervisor.cert.expiring"
	NotifySnapPolicyFail         = "snapshot.policy.failed"
	NotifyEnrolmentRequest       = "ca.enrolment.request"
	NotifyTaskFailed             = "command.failed"
	NotifyTaskCancelled          = "command.cancelled"
	NotifyTaskUnknown            = "command.unknown"
)

// AllNotifyTypes drives the UI checkbox list. Add new constants here
// when wiring new triggers.
var AllNotifyTypes = []string{
	"alarm.fired", "alarm.cleared",
	NotifyVMCrashed,
	NotifyVMRecovered,
	NotifyHostOffline,
	NotifyHostRecovered,
	NotifyMigrationDone,
	NotifyMigrationFailed,
	NotifyTLSExpiring,
	NotifyCAExpiring,
	NotifyHypervisorCertExpiring,
	NotifySnapPolicyFail,
	NotifyTaskFailed,
	NotifyTaskCancelled,
	NotifyTaskUnknown,
	NotifyEnrolmentRequest,
}

// An explicit channel selection replaces the global defaults, even
// when every entry is false. Use the same rule for admission and delivery.
func channelEventTypes(cfg *models.NotificationConfig, ch *models.NotificationChannel) map[string]bool {
	if ch == nil || !ch.Enabled {
		return nil
	}
	if len(ch.EventTypes) > 0 {
		return ch.EventTypes
	}
	return cfg.EventTypes
}

// Called with s.mu held. Publish a fresh union so a burst of unwanted
// events costs one lookup per event and never contends for the store lock.
func (s *Store) refreshNotificationTypesLocked() {
	types := make(map[string]bool)
	if cfg := s.notifications; cfg != nil {
		for _, ch := range cfg.Channels {
			for kind, enabled := range channelEventTypes(cfg, ch) {
				if enabled {
					types[kind] = true
				}
			}
		}
	}
	s.notifyTypes.Store(&types)
}

// startNotificationDispatcher launches the worker once at boot.
func (s *Store) startNotificationDispatcher(ctx context.Context) {
	s.mu.Lock()
	if s.notifyQueue == nil {
		s.notifyQueue = make(chan *models.NotificationEvent, notifyQueueSize)
	}
	s.refreshNotificationTypesLocked()
	s.mu.Unlock()
	s.goWork("notifications", func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-s.notifyQueue:
				s.dispatchNotification(ev)
			}
		}
	})
}

// fireNotification is the single entry point every trigger calls.
// Non-blocking: if the queue is full, the event is dropped with a log
// line so a slow webhook can never back up the calling path.
func (s *Store) fireNotification(ev *models.NotificationEvent) {
	if s == nil || ev == nil {
		return
	}
	if s.notifyQueue == nil {
		return
	}
	if types := s.notifyTypes.Load(); types != nil && !(*types)[ev.Type] {
		return
	}
	if ev.At.IsZero() {
		ev.At = time.Now().UTC()
	}
	select {
	case s.notifyQueue <- ev:
	default:
		log.Printf("notifications: queue full, dropping %s", ev.Type)
	}
}

func (s *Store) notificationsSnapshot() *models.NotificationConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.notifications == nil {
		return nil
	}
	cp := *s.notifications
	if s.notifications.EventTypes != nil {
		cp.EventTypes = make(map[string]bool, len(s.notifications.EventTypes))
		for k, v := range s.notifications.EventTypes {
			cp.EventTypes[k] = v
		}
	}
	if s.notifications.Channels != nil {
		// Copy the channels, not the pointers: the settings handler masks the
		// secrets in its copy, and the dispatcher updates the live ones.
		cp.Channels = make([]*models.NotificationChannel, len(s.notifications.Channels))
		for i, ch := range s.notifications.Channels {
			c := *ch
			c.EventTypes = maps.Clone(ch.EventTypes)
			cp.Channels[i] = &c
		}
	}
	return &cp
}

// GetNotifications returns the current config (defensive copy).
func (s *Store) GetNotifications() *models.NotificationConfig {
	return s.notificationsSnapshot()
}

// SetNotifications replaces the entire config. Validation lives in
// the handler.
func (s *Store) SetNotifications(cfg *models.NotificationConfig) {
	s.mu.Lock()
	s.notifications = cfg
	s.refreshNotificationTypesLocked()
	s.mu.Unlock()
	s.AsyncSave()
}

func (s *Store) dispatchNotification(ev *models.NotificationEvent) {
	cfg := s.notificationsSnapshot()
	if cfg == nil || len(cfg.Channels) == 0 {
		return
	}
	for _, ch := range cfg.Channels {
		// Settings can change while the event waits in the queue.
		if !channelEventTypes(cfg, ch)[ev.Type] {
			continue
		}
		// "discord-gateway" channels short-circuit through the gateway
		// queue (v5.52.0). The pure sendNotification helper deliberately
		// has no store handle — gateway needs the bounded send-worker
		// + state-machine in discord_gateway.go, so it lives here.
		if ch.Kind == "discord-gateway" {
			s.enqueueDiscordGwEvent(ev)
			s.recordChannelResult(ch.ID, nil)
			continue
		}
		err := sendNotification(cfg, ch, ev)
		s.recordChannelResult(ch.ID, err)
		if err != nil {
			log.Printf("notifications: %s (%s) failed: %v", ch.Name, ch.Kind, err)
		}
	}
}

// sendNotification dispatches one event to one channel. Pure helper
// (no store reference) to keep the transport code easy to reason
// about and trivially testable.
func sendNotification(cfg *models.NotificationConfig, ch *models.NotificationChannel, ev *models.NotificationEvent) error {
	switch ch.Kind {
	case "webhook":
		return sendWebhook(ch, ev)
	case "email":
		return sendEmail(cfg, ch, ev)
	default:
		return fmt.Errorf("unknown channel kind %q", ch.Kind)
	}
}

func sendWebhook(ch *models.NotificationChannel, ev *models.NotificationEvent) error {
	if ch.WebhookURL == "" {
		return errors.New("webhook url required")
	}
	body, err := webhookPayload(ch.WebhookURL, ch.WebhookFormat, ev)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, ch.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "kvm-center/"+Version)
	if ch.WebhookSecret != "" {
		mac := hmac.New(sha256.New, []byte(ch.WebhookSecret))
		mac.Write(body)
		req.Header.Set("X-KVMCenter-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	return deliver(req)
}

// webhookPayload picks a body shape compatible with the destination.
// `format` overrides the URL-host autodetect; pass "" to keep the
// pre-v5.4.4 behaviour. "generic" always sends the raw event JSON so
// custom receivers (n8n, Zapier, your own HTTP listener) get every
// structured field.
func webhookPayload(rawURL, format string, ev *models.NotificationEvent) ([]byte, error) {
	if format == "" {
		host := ""
		if u, err := url.Parse(rawURL); err == nil {
			host = strings.ToLower(u.Host)
		}
		switch {
		case strings.HasSuffix(host, "discord.com"), strings.HasSuffix(host, "discordapp.com"):
			format = "discord"
		case strings.HasSuffix(host, "slack.com"):
			format = "slack"
		default:
			format = "generic"
		}
	}
	switch format {
	case "discord":
		return discordPayload(ev)
	case "slack":
		return slackPayload(ev)
	default:
		return json.Marshal(ev)
	}
}

// discordPayload ships a Discord embed — color-coded by severity,
// with the resource as a clickable title link back to kvm-center.
//
// Discord refuses the whole message when a title has more than 256 characters,
// a field more than 1024, or there are more than 25 fields or 6000 characters
// in all. The output of a failed command easily does, so texts are shortened.
func discordPayload(ev *models.NotificationEvent) ([]byte, error) {
	color := severityColorInt(ev.Severity)
	fields := []map[string]any{
		{"name": "Severity", "value": strings.ToUpper(ev.Severity), "inline": true},
		{"name": "Type", "value": "`" + ev.Type + "`", "inline": true},
	}
	if ev.Resource != "" {
		fields = append(fields, map[string]any{"name": "Resource", "value": "`" + ev.Resource + "`", "inline": false})
	}
	for _, k := range sortedKeys(ev.Detail) {
		v := ev.Detail[k]
		if k == "" || v == "" {
			continue
		}
		if len(fields) == 25 {
			break
		}
		fields = append(fields, map[string]any{"name": clip(k, 256), "value": clip(v, 1024), "inline": true})
	}
	embed := map[string]any{
		"title":       clip(ev.Title, 256),
		"description": clip(ev.Message, 2048),
		"color":       color,
		"timestamp":   ev.At.UTC().Format(time.RFC3339),
		"fields":      fields,
		"footer":      map[string]any{"text": "kvm-center " + Version},
	}
	if link := resourceLink(ev.Resource); link != "" {
		embed["url"] = link
	}
	return json.Marshal(map[string]any{
		"username": "kvm-center",
		"embeds":   []any{embed},
	})
}

// clip shortens s to at most n characters.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// slackPayload ships an attachments envelope — same idea: color-coded
// sidebar, fields for severity/type/resource, footer with version.
func slackPayload(ev *models.NotificationEvent) ([]byte, error) {
	fields := []map[string]any{
		{"title": "Severity", "value": strings.ToUpper(ev.Severity), "short": true},
		{"title": "Type", "value": "`" + ev.Type + "`", "short": true},
	}
	if ev.Resource != "" {
		fields = append(fields, map[string]any{"title": "Resource", "value": "`" + ev.Resource + "`", "short": false})
	}
	for k, v := range ev.Detail {
		if k == "" || v == "" {
			continue
		}
		fields = append(fields, map[string]any{"title": k, "value": v, "short": true})
	}
	att := map[string]any{
		"fallback":  severityIcon(ev.Severity) + " " + ev.Title + " — " + ev.Message,
		"color":     severityColorHex(ev.Severity),
		"title":     ev.Title,
		"text":      ev.Message,
		"fields":    fields,
		"footer":    "kvm-center " + Version,
		"ts":        ev.At.UTC().Unix(),
		"mrkdwn_in": []string{"text", "fields"},
	}
	if link := resourceLink(ev.Resource); link != "" {
		att["title_link"] = link
	}
	return json.Marshal(map[string]any{
		"username":    "kvm-center",
		"attachments": []any{att},
	})
}

// resourceLink synthesises a link back into the SPA for the resource
// the event refers to. Best-effort — only the resource shapes the UI
// actually has routes for (vm, host, migration) get a link.
func resourceLink(resource string) string {
	if resource == "" {
		return ""
	}
	base := strings.TrimRight(notificationLinkBase(notifyStore), "/")
	if base == "" {
		return ""
	}
	switch {
	case strings.HasPrefix(resource, "vm/"):
		return base + "/vms/" + strings.TrimPrefix(resource, "vm/")
	case strings.HasPrefix(resource, "host/"):
		return base + "/hosts/" + strings.TrimPrefix(resource, "host/")
	case strings.HasPrefix(resource, "migration/"):
		return base + "/migrations"
	}
	return ""
}

// notifyStore holds a reference to the persistence layer so
// notificationLinkBase can pull Features.PublicURL at render time.
// Set once at server boot in main.go.
var notifyStore *Store

// notificationLinkBase is the public URL the SPA is reachable at.
// Prefers Features.PublicURL (operator-configured, editable from
// Settings); falls back to KVM_CENTER_PUBLIC_URL env for bootstrap
// parity. Empty disables deep links entirely.
func notificationLinkBase(store *Store) string {
	if store != nil {
		if u := strings.TrimSpace(store.GetFeatures().PublicURL); u != "" {
			return u
		}
	}
	return strings.TrimSpace(envOrDefault("KVM_CENTER_PUBLIC_URL", ""))
}

func severityIcon(sev string) string {
	switch sev {
	case "critical":
		return "🔴"
	case "warning":
		return "🟡"
	default:
		return "🟢"
	}
}

func severityColorInt(sev string) int {
	switch sev {
	case "critical":
		return 0xE74C3C
	case "warning":
		return 0xF1C40F
	default:
		return 0x2ECC71
	}
}

func severityColorHex(sev string) string {
	switch sev {
	case "critical":
		return "#E74C3C"
	case "warning":
		return "#F1C40F"
	default:
		return "good"
	}
}

// smtpServer is where the SMTP password is sent to.
func smtpServer(cfg *models.NotificationConfig) string {
	return strings.ToLower(cfg.SMTPHost) + ":" + strconv.Itoa(cmp.Or(cfg.SMTPPort, 587))
}

func sendEmail(cfg *models.NotificationConfig, ch *models.NotificationChannel, ev *models.NotificationEvent) error {
	if cfg.SMTPHost == "" {
		return errors.New("smtp_host not configured (Notifications → SMTP)")
	}
	if ch.EmailTo == "" {
		return errors.New("email_to required on channel")
	}
	from := ch.EmailFrom
	if from == "" {
		from = cfg.SMTPFrom
	}
	if from == "" {
		return errors.New("email_from required (channel or global SMTP From)")
	}
	port := cmp.Or(cfg.SMTPPort, 587)
	tos := splitAndTrim(ch.EmailTo, ",")
	if len(tos) == 0 {
		return errors.New("email_to required on channel")
	}
	// Encoded when it is not plain ASCII, which also covers line breaks.
	subject := mime.QEncoding.Encode("utf-8", "["+strings.ToUpper(ev.Severity)+"] "+ev.Title)
	var body bytes.Buffer
	body.WriteString("From: " + from + "\r\n")
	body.WriteString("To: " + strings.Join(tos, ", ") + "\r\n")
	body.WriteString("Subject: " + subject + "\r\n")
	body.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	body.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n")
	body.WriteString(ev.Message + "\n\n")
	body.WriteString("Type: " + ev.Type + "\n")
	body.WriteString("Resource: " + ev.Resource + "\n")
	body.WriteString("At: " + ev.At.Format(time.RFC3339) + "\n")
	for k, v := range ev.Detail {
		body.WriteString(k + ": " + v + "\n")
	}

	var auth smtp.Auth
	if cfg.SMTPUser != "" {
		auth = smtp.PlainAuth("", cfg.SMTPUser, cfg.SMTPPassword, cfg.SMTPHost)
	}
	return sendMail(cfg.SMTPHost, port, auth, from, tos, body.Bytes())
}

// smtpTimeout bounds one e-mail. All channels share one worker, so a server
// that does not answer must not hold it.
var smtpTimeout = 30 * time.Second

// sendMail is smtp.SendMail with a time limit, TLS from the start on port 465,
// and addresses that may have a display name ("KVM Center <kvm@example.org>").
func sendMail(host string, port int, auth smtp.Auth, from string, to []string, msg []byte) error {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 10*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(smtpTimeout))
	tlsConf := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if port == 465 {
		conn = tls.Client(conn, tlsConf)
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return fmt.Errorf("no greeting from the SMTP server: %w", err)
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); ok && port != 465 {
		if err := c.StartTLS(tlsConf); err != nil {
			return err
		}
	}
	if auth != nil {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("the SMTP server does not offer a login here")
		}
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(bareAddress(from)); err != nil {
		return err
	}
	for _, a := range to {
		if err := c.Rcpt(bareAddress(a)); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	// The server has accepted the message; how it says goodbye does not matter.
	_ = c.Quit()
	return nil
}

func bareAddress(a string) string {
	if p, err := mail.ParseAddress(a); err == nil {
		return p.Address
	}
	return a
}

func splitAndTrim(s, sep string) []string {
	parts := strings.Split(s, sep)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func (s *Store) recordChannelResult(chID string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.notifications == nil {
		return
	}
	for _, ch := range s.notifications.Channels {
		if ch.ID != chID {
			continue
		}
		ch.LastSendAt = time.Now().UTC().Format(time.RFC3339)
		if err != nil {
			ch.LastSendError = err.Error()
		} else {
			ch.LastSendError = ""
			ch.LastSendCount++
		}
		return
	}
}

func newNotifyChannelID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "ch_" + hex.EncodeToString(b[:])
}

// ── HTTP handlers ──────────────────────────────────────────────────

const (
	AuditNotifyUpdate = "notifications.update"
	AuditNotifyTest   = "notifications.test"
)

func handleNotifications(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			cfg := store.GetNotifications()
			if cfg == nil {
				cfg = &models.NotificationConfig{
					EventTypes: map[string]bool{},
					Channels:   []*models.NotificationChannel{},
				}
			}
			// Redact passwords on read.
			if cfg.SMTPPassword != "" {
				cfg.SMTPPassword = "********"
			}
			for _, ch := range cfg.Channels {
				if ch.WebhookSecret != "" {
					ch.WebhookSecret = "********"
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"config":    cfg,
				"all_types": AllNotifyTypes,
			})
		case http.MethodPut:
			var req models.NotificationConfig
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
				return
			}
			// Preserve secrets when the client sends the masked
			// placeholder back unchanged.
			existing := store.GetNotifications()
			if req.SMTPPassword == "********" && existing != nil {
				if existing.SMTPPassword != "" && smtpServer(&req) != smtpServer(existing) {
					// Nobody can read the stored password, so it must not go
					// to another server without being entered again.
					writeError(w, http.StatusBadRequest, "the SMTP server changed: enter the SMTP password again, or clear it")
					return
				}
				req.SMTPPassword = existing.SMTPPassword
			}
			existingByID := map[string]*models.NotificationChannel{}
			if existing != nil {
				for _, c := range existing.Channels {
					existingByID[c.ID] = c
				}
			}
			if slices.Contains(req.Channels, nil) {
				writeError(w, http.StatusBadRequest, "a channel must be an object, not null")
				return
			}
			for _, ch := range req.Channels {
				if ch.ID == "" {
					ch.ID = newNotifyChannelID()
				}
				if ch.WebhookSecret == "********" {
					if old, ok := existingByID[ch.ID]; ok {
						ch.WebhookSecret = old.WebhookSecret
					} else {
						ch.WebhookSecret = ""
					}
				}
				// Carry forward observability fields from existing channel.
				if old, ok := existingByID[ch.ID]; ok {
					ch.LastSendAt = old.LastSendAt
					ch.LastSendError = old.LastSendError
					ch.LastSendCount = old.LastSendCount
				}
			}
			if req.EventTypes == nil {
				req.EventTypes = map[string]bool{}
			}
			store.SetNotifications(&req)
			notifyDetail := map[string]string{"channels": strconv.Itoa(len(req.Channels))}
			audit(store, r, AuditNotifyUpdate, "notifications", notifyDetail, true, "")
			recordOperatorTask(store, r, AuditNotifyUpdate, "notifications", notifyDetail, true, "")
			writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		default:
			writeError(w, http.StatusMethodNotAllowed, "GET / PUT only")
		}
	}
}

// handleNotificationTest fires a synthetic event through a single
// channel — operator-friendly "did this actually work" button.
func handleNotificationTest(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		var req struct {
			ChannelID string `json:"channel_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			return
		}
		cfg := store.GetNotifications()
		if cfg == nil {
			writeError(w, http.StatusNotFound, "no notification config")
			return
		}
		var target *models.NotificationChannel
		for _, c := range cfg.Channels {
			if c.ID == req.ChannelID {
				target = c
				break
			}
		}
		if target == nil {
			writeError(w, http.StatusNotFound, "channel not found")
			return
		}
		ev := &models.NotificationEvent{
			Type:     "test",
			Title:    "kvm-center test notification",
			Message:  "If you can read this, " + target.Name + " is wired up correctly.",
			Severity: "info",
			At:       time.Now().UTC(),
		}
		// Pull the unredacted config for the actual send.
		fullCfg := func() *models.NotificationConfig {
			store.mu.RLock()
			defer store.mu.RUnlock()
			if store.notifications == nil {
				return cfg
			}
			cp := *store.notifications
			return &cp
		}()
		var err error
		if target.Kind == "discord-gateway" { // see dispatchNotification
			err = newGatewayClient(store).sendTestCard(r.Context())
		} else {
			err = sendNotification(fullCfg, target, ev)
		}
		store.recordChannelResult(target.ID, err)
		if err != nil {
			audit(store, r, AuditNotifyTest, "channel/"+target.ID, nil, false, err.Error())
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		audit(store, r, AuditNotifyTest, "channel/"+target.ID, nil, true, "")
		writeJSON(w, http.StatusOK, map[string]string{"status": "sent"})
	}
}

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// A script copies a record by reading it, changing it and posting it.
func TestCopiedPolicyOrProviderIsNew(t *testing.T) {
	s := newTestStore(t)
	post := func(h http.Handler, record any) (int, map[string]any) {
		body, _ := json.Marshal(record)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body))))
		var created map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &created)
		return w.Code, created
	}

	policy := models.SnapshotPolicy{ID: "nightly", Name: "nightly", Enabled: true, EveryMinutes: 1440, RetentionKeep: 7, VMUUIDs: []string{"u-1"}}
	if code, created := post(handleSnapshotPolicies(s), policy); code != http.StatusOK || created["id"] != "nightly" {
		t.Fatalf("policy with an ID of its own: %d %v", code, created)
	}
	copied := policy
	copied.Name, copied.EveryMinutes, copied.LastRunAt, copied.LastRunError = "weekly", 10080, time.Now().Add(24*time.Hour), "failed"
	code, created := post(handleSnapshotPolicies(s), copied)
	id, _ := created["id"].(string)
	if code != http.StatusOK || id == "" || id == "nightly" {
		t.Fatalf("copy of a policy: %d %v", code, created)
	}
	if p := s.GetSnapshotPolicy("nightly"); p.Name != "nightly" || p.EveryMinutes != 1440 {
		t.Errorf("the original policy became %+v", p)
	}
	if p := s.GetSnapshotPolicy(id); !p.LastRunAt.IsZero() || p.LastRunError != "" {
		t.Errorf("a new policy has run already: %+v", p)
	}

	provider := models.IdentityProvider{Name: "corp", Kind: "oidc", Issuer: "https://one.example.test", ClientID: "one"}
	if code, created := post(handleIDPsCreate(s), provider); code != http.StatusOK {
		t.Fatalf("provider: %d %v", code, created)
	} else {
		provider.ID, _ = created["id"].(string)
	}
	other := provider
	other.Name, other.Issuer = "other", "https://two.example.test"
	if code, created := post(handleIDPsCreate(s), other); code != http.StatusOK || created["id"] == provider.ID {
		t.Errorf("copy of a provider: %d %v", code, created)
	}
	if p := s.GetIDP(provider.ID); p == nil || p.Name != "corp" || p.Issuer != provider.Issuer {
		t.Errorf("the original provider became %+v", p)
	}
}

func TestPolicySnapshotsOfAnotherPolicy(t *testing.T) {
	at := time.Now()
	for _, c := range []struct {
		policy, name string
		own          bool
	}{
		{"db", snapshotName("db", at), true},
		{"db", snapshotName("db-weekly", at), false},
		{"db-weekly", snapshotName("db-weekly", at), true},
		{"db", "policy-db-before-upgrade", false},
		{"db", "by-hand", false},
	} {
		if own := isPolicySnapshot(c.policy, c.name); own != c.own {
			t.Errorf("policy %s, snapshot %s: %v", c.policy, c.name, own)
		}
	}
}

func TestNotificationSettingsRefuseNullChannel(t *testing.T) {
	s := newTestStore(t)
	w := httptest.NewRecorder()
	handleNotifications(s)(w, httptest.NewRequest(http.MethodPut, "/", strings.NewReader(`{"channels":[null]}`)))
	if w.Code != http.StatusBadRequest || s.GetNotifications() != nil && len(s.GetNotifications().Channels) > 0 {
		t.Errorf("null channel: %d %s", w.Code, w.Body)
	}
}

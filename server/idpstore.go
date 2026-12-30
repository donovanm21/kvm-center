package main

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"kvm-center/internal/models"
)

// ── IdentityProvider CRUD ──────────────────────────────────────────

func (s *Store) ListIDPs() []*models.IdentityProvider {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*models.IdentityProvider, 0, len(s.idps))
	for _, p := range s.idps {
		cp := *p
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func (s *Store) GetIDP(id string) *models.IdentityProvider {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.idps[id]
	if !ok {
		return nil
	}
	cp := *p
	return &cp
}

// checkIDP names a field without which the provider cannot work.
func checkIDP(p *models.IdentityProvider) error {
	if strings.TrimSpace(p.Name) == "" {
		return errors.New("name required")
	}
	// client_id only exists in OAuth2 / OIDC. LDAP and SAML have none, and
	// their forms don't ask for one.
	if p.Kind != "ldap" && p.Kind != "saml" && p.ClientID == "" {
		return errors.New("client_id required")
	}
	return nil
}

// keepsSecretForNewAddress names the secret that an edit left alone although
// it changed where that secret is sent. Nobody can read a stored secret, so it
// must not go to another server without being entered again.
func keepsSecretForNewAddress(old, next *models.IdentityProvider) string {
	if old.ClientSecret != "" && next.ClientSecret == old.ClientSecret &&
		(next.Kind != old.Kind || next.Issuer != old.Issuer || next.TokenURL != old.TokenURL) {
		return "client secret"
	}
	if old.LDAP != nil && next.LDAP != nil && old.LDAP.BindPassword != "" &&
		next.LDAP.BindPassword == old.LDAP.BindPassword && next.LDAP.URL != old.LDAP.URL {
		return "bind password"
	}
	return ""
}

func (s *Store) CreateIDP(p *models.IdentityProvider) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := checkIDP(p); err != nil {
		return err
	}
	if _, err := sealIDPSecrets(p); err != nil {
		return err
	}
	// What was read from another provider must not replace that one.
	if p.ID == "" || s.idps[p.ID] != nil {
		p.ID = newID("idp")
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now()
	}
	stored := *p
	s.idps[p.ID] = &stored
	return nil
}

// UpdateIDP applies mutate to a copy, so a failed update changes nothing and
// the providers handed out by GetIDP and ListIDPs never change underneath
// their reader.
func (s *Store) UpdateIDP(id string, mutate func(*models.IdentityProvider) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.idps[id]
	if !ok {
		return errors.New("provider not found")
	}
	next := cloneIDP(p)
	if err := mutate(next); err != nil {
		return err
	}
	// A provider that was incomplete before can still be disabled or renamed.
	if err := checkIDP(next); err != nil && checkIDP(p) == nil {
		return err
	}
	if secret := keepsSecretForNewAddress(p, next); secret != "" {
		return fmt.Errorf("the address of the provider changed: enter the %s again", secret)
	}
	if _, err := sealIDPSecrets(next); err != nil {
		return err
	}
	s.idps[id] = next
	return nil
}

// SealStoredIDPSecrets encrypts the provider secrets that earlier versions
// stored in plain text and reports how many providers it changed.
func (s *Store) SealStoredIDPSecrets() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for id, p := range s.idps {
		if p == nil {
			continue
		}
		next := cloneIDP(p)
		changed, err := sealIDPSecrets(next)
		if err != nil {
			return n, err
		}
		if changed {
			s.idps[id] = next
			n++
		}
	}
	return n, nil
}

func cloneIDP(p *models.IdentityProvider) *models.IdentityProvider {
	cp := *p
	if p.LDAP != nil {
		l := *p.LDAP
		cp.LDAP = &l
	}
	return &cp
}

// sealIDPSecrets encrypts the secrets p holds in plain text. Every write goes
// through it, so none reaches the database, data.json or a backup unencrypted.
func sealIDPSecrets(p *models.IdentityProvider) (changed bool, err error) {
	secrets := []*string{&p.ClientSecret}
	if p.LDAP != nil {
		secrets = append(secrets, &p.LDAP.BindPassword)
	}
	for _, v := range secrets {
		sealed, err := EncryptSecret(*v)
		if err != nil {
			return changed, fmt.Errorf("encrypt provider secret: %w", err)
		}
		if sealed != *v {
			*v, changed = sealed, true
		}
	}
	return changed, nil
}

func (s *Store) DeleteIDP(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.idps[id]; !ok {
		return errors.New("provider not found")
	}
	delete(s.idps, id)
	return nil
}

// FindUserByExternalID returns the local user linked to (providerID, subject),
// or nil if no account is linked yet.
func (s *Store) FindUserByExternalID(providerID, subject string) *models.User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range s.users {
		for _, ext := range u.ExternalIDs {
			if ext.ProviderID == providerID && ext.Subject == subject {
				cp := *u
				return &cp
			}
		}
	}
	return nil
}

// adoptRawGUID gives the account that earlier versions linked to the bytes of a
// directory's GUID the text form of it. The bytes did not survive being saved:
// those that are no text came back as U+FFFD, and the account was not found
// again. Where that led to several accounts, the oldest is the real one.
func (s *Store) adoptRawGUID(providerID, raw, subject string) {
	if s.FindUserByExternalID(providerID, subject) != nil {
		return
	}
	saved := string([]rune(raw))
	s.mu.Lock()
	defer s.mu.Unlock()
	var found *models.User
	at := 0
	for _, u := range s.users {
		for i, ext := range u.ExternalIDs {
			if ext.ProviderID == providerID && (ext.Subject == raw || ext.Subject == saved) && (found == nil || u.CreatedAt.Before(found.CreatedAt)) {
				found, at = u, i
			}
		}
	}
	if found != nil {
		found.ExternalIDs = slices.Clone(found.ExternalIDs)
		found.ExternalIDs[at].Subject = subject
	}
}

// LinkExternalIdentity attaches an external identity to a local user. Safe
// to call repeatedly — refreshes the linked_at and email fields.
func (s *Store) LinkExternalIdentity(userID string, ext models.ExternalIdentity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[userID]
	if !ok {
		return errors.New("user not found")
	}
	ext.LinkedAt = time.Now()
	for i, e := range u.ExternalIDs {
		if e.ProviderID == ext.ProviderID && e.Subject == ext.Subject {
			u.ExternalIDs = slices.Clone(u.ExternalIDs) // copies of the user share the old list
			u.ExternalIDs[i] = ext
			return nil
		}
	}
	u.ExternalIDs = append(u.ExternalIDs, ext)
	return nil
}

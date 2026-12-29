package main

import (
	"errors"
	"fmt"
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

func (s *Store) CreateIDP(p *models.IdentityProvider) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.Name == "" {
		return errors.New("name required")
	}
	// client_id only exists in OAuth2 / OIDC. LDAP and SAML have none, and
	// their forms don't ask for one.
	if p.Kind != "ldap" && p.Kind != "saml" && p.ClientID == "" {
		return errors.New("client_id required")
	}
	if _, err := sealIDPSecrets(p); err != nil {
		return err
	}
	if p.ID == "" {
		p.ID = newID("idp")
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now()
	}
	s.idps[p.ID] = p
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
			u.ExternalIDs[i] = ext
			return nil
		}
	}
	u.ExternalIDs = append(u.ExternalIDs, ext)
	return nil
}

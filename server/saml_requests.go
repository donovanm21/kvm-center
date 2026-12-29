package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewjam/saml"
)

const (
	// How long a user may take to sign in at the identity provider.
	samlRequestLifetime = time.Hour
	samlRequestContent  = 8 + 12 // the time and random bytes
)

// samlRequestKey signs the IDs of sign-in requests, so that an answer can be
// recognised without keeping a record of everybody who opened the sign-in page.
// Sign-ins that are under way when the server restarts have to be repeated.
var samlRequestKey = func() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails
	return key
}()

func samlRequestMAC(providerID string, content []byte) []byte {
	mac := hmac.New(sha256.New, samlRequestKey)
	mac.Write(content) // of fixed length
	mac.Write([]byte(providerID))
	return mac.Sum(nil)[:16]
}

func newSAMLRequestID(providerID string, now time.Time) string {
	content := make([]byte, samlRequestContent)
	binary.BigEndian.PutUint64(content, uint64(now.Unix()))
	_, _ = rand.Read(content[8:])
	return "id-" + hex.EncodeToString(append(content, samlRequestMAC(providerID, content)...))
}

func isSAMLRequestID(providerID, id string, now time.Time) bool {
	raw, err := hex.DecodeString(strings.TrimPrefix(id, "id-"))
	if err != nil || len(raw) < samlRequestContent || !hmac.Equal(raw[samlRequestContent:], samlRequestMAC(providerID, raw[:samlRequestContent])) {
		return false
	}
	age := now.Sub(time.Unix(int64(binary.BigEndian.Uint64(raw)), 0))
	return age <= samlRequestLifetime
}

// samlAnswersRequest decides which request a response may name: none, when the
// user started at the identity provider, or one that this server made for it.
func samlAnswersRequest(providerID string) func(saml.Response, []string) error {
	return func(response saml.Response, possible []string) error {
		id := response.InResponseTo
		if id == "" {
			return nil
		}
		// The assertion inside a response has to name the same request.
		if len(possible) > 0 && !slices.Contains(possible, id) {
			return errors.New("the response and its assertion answer different requests")
		}
		if !isSAMLRequestID(providerID, id, time.Now()) {
			return errors.New("InResponseTo names no current sign-in request of this server; start the sign-in again")
		}
		return nil
	}
}

// samlUsed remembers assertions until they expire, so that each signs in once.
var samlUsed samlUsedAssertions

type samlUsedAssertions struct {
	mu    sync.Mutex
	until map[string]time.Time
}

// scope keeps the IDs of identity providers apart.
func (u *samlUsedAssertions) scope(providerID string) saml.AssertionReplayCache {
	return samlUsedScope{u, providerID}
}

type samlUsedScope struct {
	used       *samlUsedAssertions
	providerID string
}

func (s samlUsedScope) Consume(id string, expiresAt time.Time) error {
	s.used.mu.Lock()
	defer s.used.mu.Unlock()
	now := time.Now()
	for key, until := range s.used.until {
		if now.After(until) {
			delete(s.used.until, key)
		}
	}
	key := s.providerID + "\x00" + id
	if _, ok := s.used.until[key]; ok {
		return saml.ErrAssertionReplayed
	}
	if s.used.until == nil {
		s.used.until = map[string]time.Time{}
	}
	s.used.until[key] = expiresAt
	return nil
}

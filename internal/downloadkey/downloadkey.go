// Package downloadkey lets a program that KVM Center installed check that a
// new version of itself comes from the same server. The program keeps the
// server's Ed25519 public key from its first contact and follows a change of
// that key only when the old key signed the new one.
package downloadkey

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Manifest is published next to a download, as <name>.sig.
type Manifest struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Sig    []byte `json:"sig"`
}

// Rotation records that the owner of the old key introduced the new one.
type Rotation struct {
	Old string `json:"old"`
	New string `json:"new"`
	Sig []byte `json:"sig"`
}

// The prefixes keep a signature from being used for another purpose: the same
// key signs migration grants and the digests of the agent.
func manifestMessage(name, digest string) []byte {
	return []byte("kvm-center download v1\n" + name + "\n" + digest)
}

func rotationMessage(oldKey, newKey string) []byte {
	return []byte("kvm-center key rotation v1\n" + oldKey + "\n" + newKey)
}

// SignManifest describes the file name with the given SHA-256 digest.
func SignManifest(sign func([]byte) []byte, name string, digest []byte) Manifest {
	sum := hex.EncodeToString(digest)
	return Manifest{Name: name, SHA256: sum, Sig: sign(manifestMessage(name, sum))}
}

// Check returns nil only if key signed exactly this file under this name.
func (m Manifest) Check(key ed25519.PublicKey, name string, digest []byte) error {
	if len(digest) != sha256.Size || m.Name != name || m.SHA256 != hex.EncodeToString(digest) {
		return fmt.Errorf("the signed file is %q (sha256 %s), not %q (sha256 %x)", m.Name, m.SHA256, name, digest)
	}
	if len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, manifestMessage(name, m.SHA256), m.Sig) {
		return errors.New("the signature does not match the known key of the server")
	}
	return nil
}

// SignRotation lets the old key introduce the new one.
func SignRotation(old ed25519.PrivateKey, next ed25519.PublicKey) Rotation {
	r := Rotation{Old: hex.EncodeToString(old.Public().(ed25519.PublicKey)), New: hex.EncodeToString(next)}
	r.Sig = ed25519.Sign(old, rotationMessage(r.Old, r.New))
	return r
}

// Follow returns current if the known key introduced it, directly or through
// the keys in between. Rotations are in the order in which they happened.
func Follow(known, current ed25519.PublicKey, rotations []Rotation) (ed25519.PublicKey, error) {
	trusted := map[string]bool{hex.EncodeToString(known): true}
	for _, r := range rotations {
		old, err := ParseKey(r.Old)
		if err == nil && trusted[r.Old] && ed25519.Verify(old, rotationMessage(r.Old, r.New), r.Sig) {
			trusted[r.New] = true
		}
	}
	if len(current) != ed25519.PublicKeySize || !trusted[hex.EncodeToString(current)] {
		return nil, errors.New("the server has another key, and the known key did not introduce it")
	}
	return current, nil
}

// ParseKey reads a public key in hexadecimal form.
func ParseKey(s string) (ed25519.PublicKey, error) {
	key, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("not an Ed25519 public key")
	}
	return key, nil
}

package downloadkey

import (
	"crypto/ed25519"
	"crypto/sha256"
	"testing"
)

func TestManifestIsBoundToKeyNameAndContent(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	other, _, _ := ed25519.GenerateKey(nil)
	sign := func(b []byte) []byte { return ed25519.Sign(priv, b) }
	digest, changed := sha256.Sum256([]byte("binary")), sha256.Sum256([]byte("other"))
	m := SignManifest(sign, "kvm-tools-linux-amd64", digest[:])
	if err := m.Check(pub, "kvm-tools-linux-amd64", digest[:]); err != nil {
		t.Fatal(err)
	}
	forged := m
	forged.SHA256 = SignManifest(sign, "x", changed[:]).SHA256
	for name, err := range map[string]error{
		"other key":      m.Check(other, "kvm-tools-linux-amd64", digest[:]),
		"no key":         m.Check(nil, "kvm-tools-linux-amd64", digest[:]),
		"other name":     m.Check(pub, "kvm-tools-windows-amd64.exe", digest[:]),
		"other content":  m.Check(pub, "kvm-tools-linux-amd64", changed[:]),
		"changed digest": forged.Check(pub, "kvm-tools-linux-amd64", changed[:]),
		"empty manifest": Manifest{}.Check(pub, "kvm-tools-linux-amd64", digest[:]),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestFollowNeedsAnUnbrokenChain(t *testing.T) {
	var pub [4]ed25519.PublicKey
	var priv [4]ed25519.PrivateKey
	for i := range pub {
		pub[i], priv[i], _ = ed25519.GenerateKey(nil)
	}
	chain := []Rotation{SignRotation(priv[0], pub[1]), SignRotation(priv[1], pub[2])}
	for i := 0; i < 3; i++ {
		if got, err := Follow(pub[i], pub[2], chain); err != nil || !got.Equal(pub[2]) {
			t.Errorf("key %d does not lead to the current key: %v", i, err)
		}
	}
	// An attacker's key signs itself in, claims to be introduced, or skips a step.
	claimed := SignRotation(priv[3], pub[3])
	claimed.Old = chain[0].Old
	for name, c := range map[string][]Rotation{"none": nil, "own signature": {claimed}, "gap": chain[1:]} {
		target := pub[3]
		if name == "gap" {
			target = pub[2]
		}
		if _, err := Follow(pub[0], target, c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Follow(pub[2], pub[0], chain); err == nil {
		t.Error("went back to an old key")
	}
}

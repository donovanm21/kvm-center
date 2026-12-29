package backupcrypt

import (
	"encoding/base64"
	"testing"
)

func TestOpensFilesOfEarlierVersions(t *testing.T) {
	// Written by v5.61 before this package existed.
	b, err := base64.StdEncoding.DecodeString("S1ZNQ0IxCtPSRxZJhOjyDy68dZZmX+B7xK4PcSpncnlUTEWItv70vU5aIexDwwLD6Mh9SOnCG3AP0A==")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Decrypt(b, "pass wörd"); err != nil || string(got) != "tarball" {
		t.Fatalf("%q, %v", got, err)
	}
}

func TestRefusesWhatItCannotOpen(t *testing.T) {
	good, err := Encrypt([]byte("tarball"), "p")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Decrypt(good, "p"); err != nil || string(got) != "tarball" {
		t.Fatalf("%q, %v", got, err)
	}
	changed := append([]byte{}, good...)
	changed[len(changed)-1] ^= 1
	for name, c := range map[string]struct {
		data []byte
		pass string
	}{"passphrase": {good, "q"}, "changed": {changed, "p"}, "cut off": {good[:20], "p"}, "empty": {nil, "p"}, "a plain tarball": {[]byte("\x1f\x8b"), "p"}} {
		if got, err := Decrypt(c.data, c.pass); err == nil {
			t.Errorf("%s: opened as %q", name, got)
		}
	}
}

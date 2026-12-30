// Package revokedhost names the host of a certificate on the revocation list.
//
// A revocation list has serial numbers only, but libvirt tells the subject of
// its connections. With the name in the signed list, a hypervisor can close the
// connections that a revoked host already has.
package revokedhost

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
)

// Not critical, so other readers of the list ignore it.
var oid = asn1.ObjectIdentifier{2, 25, 1734091823}

// Extension is the extension of a list entry for a certificate of host.
func Extension(host string) (pkix.Extension, error) {
	value, err := asn1.MarshalWithParams(host, "utf8")
	return pkix.Extension{Id: oid, Value: value}, err
}

// Find returns the extension of an entry that was read from a list.
func Find(entry x509.RevocationListEntry) []pkix.Extension {
	for _, e := range entry.Extensions {
		if e.Id.Equal(oid) {
			return []pkix.Extension{e}
		}
	}
	return nil
}

// Of returns the host of an entry, or "" from an older server.
func Of(entry x509.RevocationListEntry) string {
	host := ""
	for _, e := range Find(entry) {
		_, _ = asn1.UnmarshalWithParams(e.Value, &host, "utf8")
	}
	return host
}

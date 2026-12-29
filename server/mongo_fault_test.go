package main

import (
	"strings"
	"testing"
)

// The driver's messages were collected from a real MongoDB 7. What the log
// gets must name the fault and nothing out of the message.
func TestMongoFaultIsNamedWithoutTheDriversWords(t *testing.T) {
	const selection = "mongo ping: server selection error: context deadline exceeded, current topology: { Type: Unknown, Servers: [{ Addr: db.example:27017, Type: Unknown, Last error: "
	for driver, want := range map[string]string{
		selection + "tls: failed to verify certificate: x509: certificate signed by unknown authority }, ] }":                           "certificate",
		selection + "dial tcp: lookup db.example on 127.0.0.53:53: no such host }, ] }":                                                 "host name",
		"error parsing uri: lookup _mongodb._tcp.db.example on 127.0.0.53:53: no such host":                                             "host name",
		"error parsing uri: open /etc/db.example/ca.crt: no such file or directory":                                                     "does not exist",
		"error parsing uri: open /etc/db.example/ca.crt: permission denied":                                                             "cannot be read",
		"error parsing uri: unescaped @ sign in user info":                                                                              "not valid",
		"mongo ping: auth error: unable to authenticate using mechanism \"SCRAM-SHA-1\": (AuthenticationFailed) Authentication failed.": "password",
		"(Unauthorized) not authorized on db.example to execute command { find: \"guest_grow_state\" }":                                 "readWrite",
		selection + "dial tcp 192.0.2.1:27017: connect: connection refused }, ] }":                                                      "nothing listens",
		selection + " connection(db.example:27017[-26]) socket was unexpectedly closed: EOF }, ] }":                                     "TLS",
		selection + "}, ] }":                             "does not answer",
		"mongodb://synthetic:fixture-secret@db.example/": "without a known description",
		`unsupported Mongo collection "db.example" requires explicit offline preservation and compatibility review`: "another version",
	} {
		got := mongoFault(driver)
		if !strings.Contains(got, want) {
			t.Errorf("%q becomes %q, want it to say %q", driver, got, want)
		}
		if strings.Contains(got, "db.example") || strings.Contains(got, "fixture-secret") {
			t.Errorf("%q gives away part of the message: %q", driver, got)
		}
	}
}

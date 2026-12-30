package logline

import (
	"bytes"
	"log"
	"testing"
)

func TestOnlyEntriesBeginALine(t *testing.T) {
	var out bytes.Buffer
	l := log.New(Writer{&out}, "", 0)
	for _, c := range [][2]string{
		{"plain entry with ünicode and a\ttab", "plain entry with ünicode and a\ttab\n"},
		{"GET /x\naudit: actor=admin action=user.login success=true", "GET /x\n\taudit: actor=admin action=user.login success=true\n"},
		{"red \x1b[31m, \r return, \u009b", "red \\u001b[31m, \\u000d return, \\u009b\n"},
		{"panic\n\ngoroutine 1", "panic\n\t\n\tgoroutine 1\n"},
		{"", "\n"},
	} {
		out.Reset()
		l.Print(c[0])
		if out.String() != c[1] {
			t.Errorf("%q was written as %q, want %q", c[0], out.String(), c[1])
		}
	}
}

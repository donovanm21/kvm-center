package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestKeyCheckRefusesWhatTheDecoderRefuses(t *testing.T) {
	for _, doc := range []string{strings.Repeat("[", 20000) + strings.Repeat("]", 20000), `{"a":1`, `{"a":1}}`, ""} {
		if json.Valid([]byte(doc)) {
			t.Fatalf("valid: %.20q", doc)
		}
		if uniqueJSONKeys([]byte(doc)) == nil {
			t.Errorf("accepted: %.20q", doc)
		}
	}
	if err := uniqueJSONKeys([]byte(` {"a":[{"b":1},{"b":2}]} `)); err != nil {
		t.Error(err)
	}
}

package affinitypolicy

import (
	"strings"
	"testing"
)

func TestUniqueJSONRefusesWhatTheDecoderRefuses(t *testing.T) {
	if uniqueJSON([]byte(strings.Repeat("[", 20000)+strings.Repeat("]", 20000))) == nil {
		t.Error("accepted")
	}
	if err := uniqueJSON([]byte(`{"a":[{"b":1},{"b":2}]}`)); err != nil {
		t.Error(err)
	}
}

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The filter of Settings → Audit log is a fixed list. An action missing from it
// cannot be searched for.
func TestAuditFilterOffersEveryAction(t *testing.T) {
	page, err := os.ReadFile("../webui-react/src/pages/settings/AuditTab.tsx")
	if err != nil {
		t.Fatal(err)
	}
	const name = `"([a-z_-]+(?:\.[a-z_-]+)+)"`
	written := regexp.MustCompile(`\bAudit\w+\s*=\s*` + name + `|\baudit(?:System)?\(\w+, (?:r, )?` + name + `|\bAction:\s+` + name)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range written.FindAllStringSubmatch(string(src), -1) {
			action := m[1] + m[2] + m[3]
			found++
			if !strings.Contains(string(page), "{ value: '"+action+"',") {
				t.Errorf("%s writes %q, which the filter does not offer", file, action)
			}
		}
	}
	if found < 60 {
		t.Fatalf("found only %d actions in the source: the pattern no longer fits", found)
	}
}

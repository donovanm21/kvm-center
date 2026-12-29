package main

import (
	"regexp"
	"strings"
	"testing"
)

var docsHref = regexp.MustCompile(`href="([^"]*)"`)

// A link that works between the files, such as authentication.md, leads nowhere
// in the web UI, which shows a page at /docs/<slug>.
func TestDocumentationLinksLeadToAPage(t *testing.T) {
	docsOnce.Do(loadDocs)
	checked := 0
	for _, page := range docsOrdered {
		for _, m := range docsHref.FindAllStringSubmatch(page.HTML, -1) {
			link := m[1]
			if strings.Contains(link, "://") || strings.HasPrefix(link, "/") && !strings.HasPrefix(link, "/docs/") {
				continue // another site, or a file of the web UI
			}
			checked++
			path, section, _ := strings.Cut(link, "#")
			target := page
			if path != "" {
				target = docsBySlug[strings.TrimPrefix(path, "/docs/")]
			}
			if target == nil || path != "" && !strings.HasPrefix(path, "/docs/") {
				t.Errorf("%s.md: no page at %s", page.Slug, link)
			} else if section != "" && !strings.Contains(target.HTML, `id="`+section+`"`) {
				t.Errorf("%s.md: no section at %s", page.Slug, link)
			}
		}
	}
	if checked == 0 {
		t.Fatal("found no links")
	}
}

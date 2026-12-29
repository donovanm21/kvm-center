package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// The password hash takes long enough for a second registration to pass the
// first check, so only the store can decide which one is the first.
func TestOnlyOneFirstRegistrationWins(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	t.Cleanup(func() { s.saveWG.Wait() })
	const tries = 6
	codes := make([]int, tries)
	var wg sync.WaitGroup
	for i := range tries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			body := fmt.Sprintf(`{"username":"admin-%d","password":"synthetic-password"}`, i)
			handleAuthRegister(s)(w, httptest.NewRequest(http.MethodPost, "/api/auth/register", strings.NewReader(body)))
			codes[i] = w.Code
		}()
	}
	wg.Wait()
	created := 0
	for _, code := range codes {
		if code == http.StatusOK {
			created++
		} else if code != http.StatusForbidden {
			t.Errorf("unexpected answer %d", code)
		}
	}
	if created != 1 || s.UserCount() != 1 {
		t.Errorf("%d registrations succeeded and %d users exist, want one", created, s.UserCount())
	}
}

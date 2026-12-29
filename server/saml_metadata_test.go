package main

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSAMLMetadataIsLoadedOnce(t *testing.T) {
	good, err := xml.Marshal(newSAMLTestIDP(t).idp.Metadata())
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/good":
			_, _ = w.Write(good)
		case "/down":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/huge":
			_, _ = w.Write([]byte(strings.Repeat(" ", samlMetadataMax) + string(good)))
		}
	}))
	defer idp.Close()

	for path, want := range map[string]string{"/good": "", "/down": "503", "/huge": "larger than"} {
		calls.Store(0)
		for range 3 {
			md, err := fetchIDPMetadata(idp.URL + path)
			switch {
			case want == "" && (err != nil || md.EntityID != samlTestIDPID):
				t.Errorf("%s: %+v, %v", path, md, err)
			case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
				t.Errorf("%s: %v", path, err)
			}
		}
		if calls.Load() != 1 {
			t.Errorf("%s was loaded %d times", path, calls.Load())
		}
	}
	if _, err := fetchIDPMetadata("http://bad host/"); err == nil {
		t.Error("accepted a broken URL")
	}
}

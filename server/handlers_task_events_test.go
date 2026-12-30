package main

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"testing"

	"kvm-center/internal/models"
)

func TestAuditRequestID(t *testing.T) {
	const id = "Req+7 /?#"
	s := &Store{audit: []*models.AuditEvent{
		{ID: "start", Action: "migration.start", Detail: map[string]string{"request_id": id}},
		{ID: "resolution", Action: "command.resolved", Resource: "request/" + id},
		{ID: "different case", Detail: map[string]string{"request_id": "req+7 /?#"}},
		{ID: "prefix", Action: "command.resolved", Resource: "request/" + id + "x"},
		{ID: "different namespace", Action: "kvm-tools.queue-update", Resource: "request/" + id},
		{ID: "unrelated", Resource: "vm/1"},
	}}
	read := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handleAuditList(s)(w, httptest.NewRequest("GET", "/api/audit?"+query, nil))
		return w
	}
	query := "request_id=" + url.QueryEscape(id)
	for _, tc := range []struct {
		query, want string
		total       int
	}{
		{query + "&limit=1", "resolution", 2},
		{query + "&limit=1&offset=1", "start", 2},
		{query + "&action=migration.start", "start", 1},
		{"limit=1", "unrelated", 6},
	} {
		w := read(tc.query)
		values, _ := url.ParseQuery(tc.query)
		var reply struct {
			RequestID string `json:"request_id"`
			Total     int
			Events    []models.AuditEvent
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.RequestID != values.Get("request_id") || reply.Total != tc.total || len(reply.Events) != 1 || reply.Events[0].ID != tc.want {
			t.Errorf("%s: got %d %s", tc.query, w.Code, w.Body.String())
		}
	}
	for _, q := range []string{"request_id=", "request_id=x&request_id=y", "request_id=%zz"} {
		if w := read(q); w.Code != 400 {
			t.Errorf("invalid query %s returned %d", q, w.Code)
		}
	}
}

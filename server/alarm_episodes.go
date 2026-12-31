package main

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"kvm-center/internal/models"
)

// Episodes share the evaluator's lifetime. Acknowledging one occurrence
// must never silence notifications or carry over to another occurrence.
const maxEndedAlarms = 500

type alarmObject struct {
	HostID string `json:"host_id,omitempty"`
	VMUUID string `json:"vm_uuid,omitempty"`
}

type alarmEpisode struct {
	alarmObject
	ID        string     `json:"id"`
	AlarmID   string     `json:"alarm_id"`
	Name      string     `json:"name"`
	Target    string     `json:"target"`
	Metric    string     `json:"metric"`
	Severity  string     `json:"severity"`
	Message   string     `json:"message"`
	Paused    bool       `json:"paused,omitempty"`
	FiredAt   time.Time  `json:"fired_at"`
	AckBy     string     `json:"ack_by,omitempty"`
	AckAt     *time.Time `json:"ack_at,omitempty"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	EndReason string     `json:"end_reason,omitempty"`
}

// Caller holds s.mu. Only a measured return to normal is a recovery.
func (s *Store) endAlarm(state *alarmState, now time.Time, reason string) {
	if state.episode == nil {
		return
	}
	ended := *state.episode
	ended.Paused = false
	ended.EndedAt = &now
	ended.EndReason = reason
	state.episode = nil
	s.endedAlarms = append(s.endedAlarms, ended)
	if len(s.endedAlarms) > maxEndedAlarms {
		s.endedAlarms = s.endedAlarms[1:]
	}
}

func (s *Store) objectAlarms(object alarmObject) ([]alarmEpisode, *time.Time) {
	return s.alarmHistory(&object)
}

// A nil scope is reserved for an explicit, read-only fleet request.
func (s *Store) alarmHistory(scope *alarmObject) ([]alarmEpisode, *time.Time) {
	s.mu.RLock()
	entries := []alarmEpisode{}
	for _, state := range s.alarmStates {
		if e := state.episode; e != nil && (scope == nil || e.alarmObject == *scope) {
			entries = append(entries, *e)
		}
	}
	active := len(entries)
	for i := len(s.endedAlarms) - 1; i >= 0; i-- {
		if e := s.endedAlarms[i]; scope == nil || e.alarmObject == *scope {
			entries = append(entries, e)
		}
	}
	at := s.lastAlarmEvaluation
	s.mu.RUnlock()
	slices.SortFunc(entries[:active], func(a, b alarmEpisode) int {
		if n := b.FiredAt.Compare(a.FiredAt); n != 0 {
			return n
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return entries, at
}

func (s *Store) acknowledgeAlarm(object alarmObject, id, actor string) (alarmEpisode, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, state := range s.alarmStates {
		if e := state.episode; e != nil && e.alarmObject == object && e.ID == id && e.AckAt == nil {
			now := time.Now().UTC()
			e.AckAt = &now
			e.AckBy = actor
			return *e, true
		}
	}
	return alarmEpisode{}, false
}

func alarmEpisodesRoute(s *Store) http.Handler {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, err := url.ParseQuery(r.URL.RawQuery)
		writeHistory := func(entries []alarmEpisode, at *time.Time) {
			writeJSON(w, 200, map[string]any{"entries": entries, "evaluated_at": at, "evaluation_error": s.resourceAlarmEvaluationError()})
		}
		if err == nil && r.Method == http.MethodGet && len(q) == 1 && len(q["scope"]) == 1 && q.Get("scope") == "fleet" {
			writeHistory(s.alarmHistory(nil))
			return
		}
		host, uuid := q.Get("host_id"), q.Get("vm_uuid")
		id := q.Get("acknowledge")
		if err != nil || len(q["host_id"])+len(q["vm_uuid"]) != 1 || strings.TrimSpace(host+uuid) == "" ||
			(r.Method == http.MethodGet && len(q) != 1) ||
			(r.Method == http.MethodPost && (len(q) != 2 || len(q["acknowledge"]) != 1 || id == "" || len(id) > 128)) {
			writeError(w, 400, "expected one object and, for acknowledgment, one occurrence ID")
			return
		}
		object := alarmObject{HostID: host, VMUUID: strings.ToLower(uuid)}
		switch r.Method {
		case http.MethodGet:
			writeHistory(s.objectAlarms(object))
		case http.MethodPost:
			e, ok := s.acknowledgeAlarm(object, id, userFromRequest(r).Username)
			if !ok {
				const msg = "Alarm is no longer active or was already acknowledged."
				audit(s, r, AuditAlarmAcknowledge, "alarms", nil, false, msg)
				writeError(w, 409, msg)
				return
			}
			audit(s, r, AuditAlarmAcknowledge, "alarms", map[string]string{"alarm_id": e.AlarmID, "episode_id": e.ID, "target": e.Target, "host_id": e.HostID, "vm_uuid": e.VMUUID}, true, "")
			writeJSON(w, 200, e)
		default:
			writeError(w, 405, "GET or POST")
		}
	})
	read := requirePerm(s, models.PermAlarmView, handler)
	write := requirePerm(s, models.PermAlarmView, requirePerm(s, models.PermAlarmAcknowledge, handler))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Keep existing user.manage tokens working only while both the
		// owner and the token still grant that permission.
		if requestAllows(s, r, models.PermUserManage) {
			handler.ServeHTTP(w, r)
		} else if r.Method == http.MethodPost {
			write.ServeHTTP(w, r)
		} else {
			read.ServeHTTP(w, r)
		}
	})
}

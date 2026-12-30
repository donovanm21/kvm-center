package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"kvm-center/internal/models"
	"reflect"
	"sort"
	"strings"
	"time"
)

type alarmTarget struct{ AlarmID, Target string }
type alarmState struct {
	BreachedSince time.Time
	object        alarmObject
	episode       *alarmEpisode
}

// alarmVM is what the online hosts report about one VM. During a migration
// there are two reports, and the VM runs when it runs on either host.
type alarmVM struct {
	name, uuid                   string
	observed, autostart, running bool
}

const resourceAlarmInterval = 30 * time.Second

func (s *Store) GetResourceAlarms() []*models.Alarm {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := cloneAlarms(s.alarms)
	for _, a := range out {
		for key, state := range s.alarmStates {
			if key.AlarmID == a.ID && state.episode != nil {
				a.FiringOn = append(a.FiringOn, key.Target)
			}
		}
		sort.Strings(a.FiringOn)
	}
	return out
}
func (s *Store) SetResourceAlarms(in []*models.Alarm) error {
	if err := validateAlarmSnapshot(in); err != nil {
		return err
	}
	next := cloneAlarms(in)
	sort.Slice(next, func(i, j int) bool { return next[i].ID < next[j].ID })
	if err := s.fitsBackup(func(d *persistData) { d.Alarms = next }); err != nil {
		return err
	}
	s.mu.Lock()
	// Retain unchanged definitions' episodes. Reset edited/disabled/deleted IDs
	// so previous thresholds or scope never leave stale firing status behind.
	previous := map[string]*models.Alarm{}
	for _, a := range s.alarms {
		previous[a.ID] = a
	}
	retained := map[string]bool{}
	for _, a := range next {
		oldDefinition := previous[a.ID]
		same := false
		if oldDefinition != nil {
			left, right := *a, *oldDefinition
			left.UpdatedAt = ""
			right.UpdatedAt = ""
			left.CreatedAt = ""
			right.CreatedAt = ""
			same = reflect.DeepEqual(left, right)
		}
		if same {
			retained[a.ID] = true
		}
	}
	for key := range s.alarmStates {
		if !retained[key.AlarmID] {
			s.endAlarm(s.alarmStates[key], time.Now().UTC(), "definition_changed")
			delete(s.alarmStates, key)
		}
	}
	s.alarms = next
	s.lastAlarmEvaluation = nil
	s.mu.Unlock()
	s.AsyncSave()
	return nil
}
func appliesAlarmHost(a *models.Alarm, id string) bool {
	if len(a.Hosts) == 0 {
		return true
	}
	for _, candidate := range a.Hosts {
		if strings.EqualFold(candidate, id) {
			return true
		}
	}
	return false
}

// evaluateResourceAlarms follows the deployed stored-inventory metric predicates.
// Skipped pool/VM targets retain episodes; actual removed targets are forgotten.
func (s *Store) evaluateResourceAlarms(now time.Time) []*models.NotificationEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := &persistData{Alarms: s.alarms, Hosts: s.hosts, VMs: s.vms, Storage: s.storage}
	if validateAlarmInventory(d) != nil {
		return nil
	}
	if s.alarmStates == nil {
		s.alarmStates = map[alarmTarget]*alarmState{}
	}
	s.lastAlarmEvaluation = &now
	seen := map[alarmTarget]bool{}
	events := []*models.NotificationEvent{}
	for _, a := range s.alarms {
		if !a.Enabled {
			continue
		}
		advance := func(object alarmObject, target string, value float64, breached, percent, skip bool) {
			key := alarmTarget{a.ID, target}
			seen[key] = true
			state := s.alarmStates[key]
			// A legacy rule names its target, but a different VM may reuse that name.
			if state != nil && state.object != object {
				s.endAlarm(state, now, "target_changed")
				delete(s.alarmStates, key)
				state = nil
			}
			paused := skip || !finiteAlarmValue(value)
			if state != nil && state.episode != nil {
				state.episode.Paused = paused
			}
			if paused {
				return
			}
			if state == nil {
				state = &alarmState{object: object}
				s.alarmStates[key] = state
			}
			if percent {
				breached = value >= a.Threshold
				if state.episode != nil {
					breached = value > a.Threshold-5
				}
			}
			eventType := ""
			severity := a.Severity
			if breached {
				if state.BreachedSince.IsZero() {
					state.BreachedSince = now
				}
				if state.episode == nil && now.Sub(state.BreachedSince) >= time.Duration(a.ForSeconds)*time.Second {
					eventType = "alarm.fired"
				}
			} else {
				state.BreachedSince = time.Time{}
				if state.episode != nil {
					s.endAlarm(state, now, "recovered")
					eventType = "alarm.cleared"
					severity = "info"
				}
			}
			if eventType != "" {
				message := fmt.Sprintf("%s: %s condition changed", target, a.Metric)
				if percent {
					message = fmt.Sprintf("%s: %s %.2f%% (threshold %.2f%%)", target, a.Metric, value, a.Threshold)
				}
				if a.Metric == alarmHostOffline {
					message = fmt.Sprintf("%s: %.0f seconds since last report (threshold %.0f seconds)", target, value, a.Threshold)
				}
				if eventType == "alarm.fired" {
					state.episode = &alarmEpisode{
						alarmObject: object, ID: rand.Text(), AlarmID: a.ID, Name: a.Name,
						Target: target, Metric: a.Metric, Severity: severity, Message: message, FiredAt: now,
					}
				}
				events = append(events, &models.NotificationEvent{Type: eventType, Title: a.Name, Message: message, Resource: target, Severity: severity, At: now, Detail: map[string]string{"alarm_id": a.ID, "metric": a.Metric, "target": target, "value": fmt.Sprint(value), "threshold": fmt.Sprint(a.Threshold)}})
			}
		}
		vms := map[string]*alarmVM{}
		for id, h := range s.hosts {
			if a.Metric != alarmVMStopped && !appliesAlarmHost(a, id) {
				continue
			}
			switch a.Metric {
			case alarmHostCPU:
				advance(alarmObject{HostID: id}, id, h.CPUUsage, false, true, false)
			case alarmHostMemory:
				advance(alarmObject{HostID: id}, id, h.MemUsage, false, true, false)
			case alarmHostOffline:
				silent := now.Sub(h.LastSeen).Seconds()
				if h.LastSeen.IsZero() {
					silent = 0
				}
				// Like the host.offline notification, it says nothing about a host that is off on purpose.
				advance(alarmObject{HostID: id}, id, silent, !h.LastSeen.IsZero() && silent >= a.Threshold, false, h.ExpectedDown)
			case alarmAgentVersion:
				want := strings.TrimPrefix(strings.TrimSpace(Version), "v")
				got := strings.TrimPrefix(strings.TrimSpace(h.AgentVersion), "v")
				advance(alarmObject{HostID: id}, id, 0, want != "" && got != "" && want != got, false, false)
			case alarmPoolUsed:
				for _, p := range s.storage[id] {
					target := id + "/" + p.Name
					if !alarmHostOnline(h, now) || p.CapacityGB <= 0 {
						advance(alarmObject{HostID: id}, target, 0, false, true, true)
						continue
					}
					value := (p.CapacityGB - p.AvailableGB) / p.CapacityGB * 100
					advance(alarmObject{HostID: id}, target, value, false, true, false)
				}
			case alarmVMStopped:
				for _, v := range s.vms[id] {
					if !appliesAlarmVM(a, v) {
						continue
					}
					key := strings.ToLower(v.Name)
					vm := vms[key]
					if vm == nil {
						vm = &alarmVM{name: v.Name, uuid: strings.ToLower(v.UUID)}
						vms[key] = vm
					}
					if alarmHostOnline(h, now) {
						vm.observed = true
						vm.autostart = vm.autostart || v.Autostart
						vm.running = vm.running || strings.EqualFold(string(v.State), "running")
					}
				}
			}
		}
		for _, vm := range vms {
			advance(alarmObject{VMUUID: vm.uuid}, vm.name, 0, vm.autostart && !vm.running, false, !vm.observed)
		}
	}
	for key := range s.alarmStates {
		if !seen[key] {
			s.endAlarm(s.alarmStates[key], now, "target_changed")
			delete(s.alarmStates, key)
		}
	}
	return events
}

func (s *Store) resourceAlarmEvaluationError() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := validateAlarmInventory(&persistData{Alarms: s.alarms, Hosts: s.hosts, VMs: s.vms, Storage: s.storage}); err != nil {
		return err.Error()
	}
	return ""
}
func (s *Store) startResourceAlarmWorker(ctx context.Context) {
	s.goWork("resource-alarms", func() {
		ticker := time.NewTicker(resourceAlarmInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				for _, event := range s.evaluateResourceAlarms(now) {
					s.fireNotification(event)
				}
			}
		}
	})
}

func validateAlarmRequest(in []*models.Alarm) error {
	if in == nil {
		return errors.New("alarms must be an array")
	}
	return validateAlarmSnapshot(in)
}

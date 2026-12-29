package main

import (
	"net/http"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// Agents of earlier versions give the name to virsh as it is.
func TestSnapshotNameThatLooksLikeAnOptionIsRefused(t *testing.T) {
	s, u := migrationFixture(t)
	s.roles["migration-role"].Permissions = []string{"vm.snapshot"}
	for _, action := range []string{"SNAPSHOT", "REVERT_SNAPSHOT", "DELETE_SNAPSHOT"} {
		w := migrationRequest(s, u, models.APICommandRequest{HostID: "source", VMUUID: "fixture-uuid", Action: action,
			Params: map[string]string{"name": "--current"}})
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "snapshot name") {
			t.Errorf("%s: %d %s", action, w.Code, w.Body)
		}
	}
	w := migrationRequest(s, u, models.APICommandRequest{HostID: "source", VMUUID: "fixture-uuid", Action: "SNAPSHOT",
		Params: map[string]string{"name": "before-update"}})
	if strings.Contains(w.Body.String(), "snapshot name") {
		t.Errorf("an ordinary name was refused: %s", w.Body)
	}
}

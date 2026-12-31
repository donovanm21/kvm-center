package main

import (
	"testing"

	"kvm-center/internal/models"
)

func TestPowerCommandsKeepResolvedUUID(t *testing.T) {
	req := models.CommandRequest{VMName: "reused", VMUUID: "22222222-2222-4222-8222-222222222222"}
	for _, action := range []string{"START", "POWER_CYCLE", "REVERT_SNAPSHOT"} {
		req.Action = action
		if target := commandExecutionTarget(req); target != req.VMUUID {
			t.Errorf("%s would follow a reused name: %s", action, target)
		}
	}
}

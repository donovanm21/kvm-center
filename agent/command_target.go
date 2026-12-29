package main

import (
	"context"
	"errors"
	"kvm-center/internal/models"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var commandUUIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func resolveVMTarget(req models.CommandRequest, lookup func(string, string) (string, error)) (models.CommandRequest, error) {
	if strings.ToUpper(req.Action) == "RETIRE" {
		return req, nil
	}
	if req.VMUUID == "" && req.VMName == "" {
		return req, errors.New("VM command requires a target")
	}
	// virsh cannot look up both directions with either identifier: domuuid
	// accepts a name but never a UUID, and domname accepts a UUID but never a
	// name. Start from what was submitted, then confirm it the other way round.
	uuid, name := req.VMUUID, ""
	if uuid != "" {
		if !commandUUIDPattern.MatchString(uuid) {
			return req, errors.New("invalid VM UUID")
		}
		raw, err := lookup("domname", uuid)
		if err != nil {
			return req, err
		}
		if name = strings.TrimSpace(raw); name == "" {
			return req, errors.New("native name unavailable")
		}
		if raw, err = lookup("domuuid", name); err != nil {
			return req, err
		}
		if !strings.EqualFold(strings.TrimSpace(raw), uuid) {
			return req, errors.New("native UUID mismatch")
		}
	} else {
		raw, err := lookup("domuuid", req.VMName)
		if err != nil {
			return req, err
		}
		if uuid = strings.TrimSpace(raw); !commandUUIDPattern.MatchString(uuid) {
			return req, errors.New("native UUID unavailable")
		}
		if raw, err = lookup("domname", uuid); err != nil {
			return req, err
		}
		name = strings.TrimSpace(raw)
	}
	if name == "" || (req.VMName != "" && name != req.VMName) {
		return req, errors.New("native UUID/name mismatch")
	}
	req.VMUUID = strings.ToLower(uuid)
	req.VMName = name
	return req, nil
}
func resolveNativeCommandTarget(req models.CommandRequest) (models.CommandRequest, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return resolveVMTarget(req, func(verb, target string) (string, error) {
		cmd := exec.CommandContext(ctx, "virsh", verb, "--", target)
		cmd.WaitDelay = time.Second
		raw, err := cmd.Output()
		return string(raw), explainLookup(err)
	})
}

// explainLookup replaces "exit status 1" with what virsh said.
func explainLookup(err error) error {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	said := strings.TrimSpace(string(exit.Stderr))
	if strings.Contains(said, "failed to get domain") {
		return errors.New("the VM is not on this host; it may have been moved or deleted")
	}
	if said == "" {
		return err
	}
	return errors.New(strings.Join(strings.Fields(said), " "))
}

// Only synchronous power dispatch has a UUID-based native execution contract.
// Migration and other existing handlers also use their target for display names
// and destination naming; retain the resolved canonical name for those actions.
func commandExecutionTarget(req models.CommandRequest) string {
	switch strings.ToUpper(req.Action) {
	case "START", "STOP", "FORCESTOP", "RESTART":
		if req.VMUUID != "" {
			return req.VMUUID
		}
	}
	if req.VMName != "" {
		return req.VMName
	}
	return req.VMUUID
}

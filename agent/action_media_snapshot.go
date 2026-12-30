package main

// CHANGE_MEDIA + DELETE_SNAPSHOT actions — extracted from
// commander.go in v5.41.0. Pure move; closes out the per-action
// dispatcher refactor (P2 #1).

import (
	"context"
	"log"
	"net/http"
	"os/exec"
	"strings"

	"kvm-center/internal/models"
)

// handleChangeMedia swaps the ISO of a CDROM target, now and for later starts.
// Params:
//
//	media_action = "insert" | "eject"
//	target       = libvirt device name (e.g. "hda", "sdb")
//	path         = pool-resident ISO path (insert only)
func handleChangeMedia(w http.ResponseWriter, req models.CommandRequest, vmTarget string) {
	action := strings.ToLower(strings.TrimSpace(req.Params["media_action"]))
	target := strings.TrimSpace(req.Params["target"])
	if target == "" {
		respond(w, false, "CHANGE_MEDIA requires params.target (CDROM device name)")
		return
	}
	if err := checkPlainName("target", target); err != nil {
		respond(w, false, err.Error())
		return
	}
	// libvirt refuses --live for a VM that is off, together with the rest.
	scope := []string{"--config"}
	if state, err := exec.Command("virsh", "domstate", vmTarget).Output(); err != nil || strings.TrimSpace(string(state)) != "shut off" {
		scope = append(scope, "--live")
	}
	var out []byte
	var err error
	switch action {
	case "eject":
		out, err = exec.Command("virsh", append([]string{"change-media", vmTarget, target, "--eject"}, scope...)...).CombinedOutput()
	case "insert":
		path := strings.TrimSpace(req.Params["path"])
		if path == "" {
			respond(w, false, "CHANGE_MEDIA insert requires params.path")
			return
		}
		if err := checkPoolFile(path, storageBrowseAllowedRoots()); err != nil {
			respond(w, false, err.Error())
			return
		}
		out, err = exec.Command("virsh", append([]string{"change-media", vmTarget, target, path, "--insert"}, scope...)...).CombinedOutput()
	default:
		respond(w, false, "CHANGE_MEDIA requires params.media_action=insert|eject")
		return
	}
	msg := strings.TrimSpace(string(out))
	if err != nil {
		log.Printf("command failed: CHANGE_MEDIA: %v — %s", err, msg)
		respond(w, false, msg)
		return
	}
	if len(scope) == 1 {
		msg = strings.TrimSuffix(msg, ".") + savedMemoryNote(vmTarget)
	}
	log.Printf("command ok: CHANGE_MEDIA vm=%s: %s", vmTarget, msg)
	respond(w, true, msg)
}

// handleDeleteSnapshot removes a libvirt domain snapshot. External
// snapshots with backing chains can't be fully deleted while the VM
// is running, so we fall back to --metadata (removes the snapshot
// record but preserves the backing disk files). The data of an internal
// snapshot is in the disk image, where nobody finds it without the record.
func handleDeleteSnapshot(w http.ResponseWriter, req models.CommandRequest, vmTarget string) {
	snapName := req.Params["name"]
	if snapName == "" {
		respond(w, false, "DELETE_SNAPSHOT requires params.name")
		return
	}
	out, err := exec.Command("virsh", "snapshot-delete", "--", vmTarget, snapName).CombinedOutput()
	if err != nil {
		if !isExternalSnapshot(vmTarget, snapName) {
			log.Printf("command failed: DELETE_SNAPSHOT vm=%s snap=%s: %v", vmTarget, snapName, err)
			respond(w, false, strings.TrimSpace(string(out)))
			return
		}
		metaOut, metaErr := exec.Command("virsh", "snapshot-delete", "--metadata", "--", vmTarget, snapName).CombinedOutput()
		if metaErr == nil {
			msg := "Snapshot metadata removed (external snapshot — disk backing files preserved): " + strings.TrimSpace(string(metaOut))
			log.Printf("command ok: DELETE_SNAPSHOT (metadata) vm=%s snap=%s", vmTarget, snapName)
			respond(w, true, msg)
			return
		}
		respond(w, false, strings.TrimSpace(string(out)))
		return
	}
	msg := strings.TrimSpace(string(out))
	log.Printf("command ok: DELETE_SNAPSHOT vm=%s snap=%s: %s", vmTarget, snapName, msg)
	respond(w, true, msg)
}

func isExternalSnapshot(vmTarget, snapName string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), vmTimeout)
	defer cancel()
	out, _ := virshRead(ctx, "snapshot-info", "--", vmTarget, snapName)
	for _, line := range strings.Split(string(out), "\n") {
		if value, ok := strings.CutPrefix(line, "Location:"); ok {
			return strings.TrimSpace(value) == "external"
		}
	}
	return false
}

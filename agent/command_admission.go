package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"kvm-center/internal/models"
)

// Serialize the check-and-claim phase. A durable store is required.
// Running claims never expire with the completed-outcome cache.
var commandAdmissions = struct {
	sync.Mutex
	running map[string]bool
}{running: make(map[string]bool)}

// claimCommand returns a completed replay, an in-progress acknowledgement,
// or ownership of a newly claimed operation (nil, false, nil).
func claimCommand(req models.CommandRequest) (*cachedOutcome, bool, error) {
	commandAdmissions.Lock()
	defer commandAdmissions.Unlock()
	if ops == nil {
		return nil, false, fmt.Errorf("durable command store unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), opsLookupDeadline)
	defer cancel()
	claimed, err := ops.ledgerClaim(ctx, req)
	if err != nil {
		return nil, false, err
	}
	if claimed {
		commandAdmissions.running[req.RequestID] = true
		return nil, false, nil
	}
	if e, ok := outcomes.get(req.RequestID); ok {
		return &e, false, nil
	}
	if commandAdmissions.running[req.RequestID] {
		return nil, true, nil
	}
	op, err := ops.Get(ctx, req.RequestID)
	if err != nil {
		return nil, false, err
	}
	if op == nil {
		return nil, false, fmt.Errorf("request is permanently admitted; retained outcome detail unavailable")
	}
	if status, body, at, ok := synthesizeOutcomeFromOp(op); ok {
		return &cachedOutcome{status: status, body: body, at: at}, false, nil
	}
	if op.State != OpStatePending && op.State != OpStateRunning {
		return nil, false, fmt.Errorf("unrecognized operation state %q", op.State)
	}
	return nil, true, nil
}

// neverAdmitted says whether it is certain that no command with this ID was
// ever accepted. A disk without space can still be read.
func neverAdmitted(id string) bool {
	commandAdmissions.Lock()
	defer commandAdmissions.Unlock()
	if ops == nil || commandAdmissions.running[id] {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), opsLookupDeadline)
	defer cancel()
	var n int
	err := ops.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM command_admissions WHERE request_id=?)+(SELECT COUNT(*) FROM operations WHERE request_id=?)`, id, id).Scan(&n)
	return err == nil && n == 0
}

// claimRefusal tells the user why a command was not accepted.
func claimRefusal(err error) string {
	if full := diskFull(err); full != "" {
		return "nothing was started: " + full + ", and the agent records each command there before it runs it. Free some space on the host, for example in the file browser of its storage, then try again"
	}
	return "nothing was started: the agent could not record the command: " + err.Error()
}

// unstoredOutcome is the answer to a command that ran, but whose end could not
// be recorded. It is no success, because a restarted agent would not know it.
func unstoredOutcome(body []byte, err error) []byte {
	var answer models.CommandResponse
	_ = json.Unmarshal(body, &answer)
	reason := cmp.Or(diskFull(err), err.Error())
	out, _ := json.Marshal(models.CommandResponse{Message: fmt.Sprintf("the command ran and ended with %q, but the agent could not record this: %s. Check the VM before you repeat it", answer.Message, reason)})
	return out
}

// diskFull says which disk is full if err comes from that, and "" otherwise.
func diskFull(err error) string {
	var e *sqlite.Error
	if errors.As(err, &e) && e.Code()&0xff == sqlite3.SQLITE_FULL {
		return "the disk of the host with " + filepath.Dir(ops.path) + " is full"
	}
	return ""
}

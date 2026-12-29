package main

// The work that a restart of the agent would cut off: a power cycle would
// leave its VM off, an edit would stop halfway, an upload would be lost.

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

var agentWork struct {
	sync.Mutex
	running []string
}

// startWork lists something as running until the returned function is called.
func startWork(what string) (done func()) {
	agentWork.Lock()
	defer agentWork.Unlock()
	agentWork.running = append(agentWork.running, what)
	return func() {
		agentWork.Lock()
		defer agentWork.Unlock()
		if i := slices.Index(agentWork.running, what); i >= 0 {
			agentWork.running = slices.Delete(agentWork.running, i, i+1)
		}
	}
}

// asWork lists the requests to a handler as running work.
func asWork(what string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer startWork(what)()
		next(w, r)
	}
}

// runningWork names what the agent is doing. It is empty when the agent may
// stop.
func runningWork() string {
	agentWork.Lock()
	defer agentWork.Unlock()
	return strings.Join(agentWork.running, ", ")
}

// waitForWork returns when nothing runs any more. An offline migration goes on
// after its command has been answered.
func waitForWork(poll time.Duration) {
	for runningWork() != "" || getMigStatus().Active {
		time.Sleep(poll)
	}
}

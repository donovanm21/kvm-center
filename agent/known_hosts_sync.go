package main

// SSH known_hosts sync (v5.46.0). Pulls the operator-curated
// known_hosts content from `/api/agents/ssh-known-hosts` and
// writes it to `/var/lib/kvm-migrator/.ssh/known_hosts` so the
// agent's SSH-transport migration paths can verify host keys when
// `Features.SSHStrictHostKeyChecking` is on.
//
// Runs once at startup (after the first telemetry post) and again
// every minute. No-op when the server returns an empty body (fresh
// install, operator hasn't curated yet).

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"os"
	"os/user"
	"strconv"
	"sync"
	"time"
)

var knownHostsPath = "/var/lib/kvm-migrator/.ssh/known_hosts"

var migratorFilesMu sync.Mutex

// migratorRefreshTick is how long a new host waits until the others know it.
const migratorRefreshTick = time.Minute

// startKnownHostsSync launches the periodic refresh loop. Failures
// are logged + tolerated; the migration paths fall back to whatever
// known_hosts already exists.
func startKnownHostsSync(serverURL string) {
	if serverURL == "" {
		return
	}
	go refreshMigratorFile("known-hosts", func() error { return pullKnownHosts(serverURL) })
}

// refreshMigratorFile pulls for as long as the agent runs, and logs an error
// once.
func refreshMigratorFile(name string, pull func() error) {
	// 30 s, so that the first telemetry comes before and the answer has this
	// host in it.
	time.Sleep(30 * time.Second)
	last := ""
	for {
		msg := ""
		if err := pull(); err != nil {
			msg = err.Error()
		}
		if msg != "" && msg != last {
			log.Printf("%s: refresh failed: %s", name, msg)
		}
		last = msg
		time.Sleep(migratorRefreshTick)
	}
}

func pullKnownHosts(serverURL string) error {
	return pullMigratorFile(serverURL+"/api/agents/ssh-known-hosts", knownHostsPath, 0o644)
}

// pullMigratorFile writes the answer to a file of the kvm-migrator user. An
// empty one means that the server has nothing yet, and keeps the file.
func pullMigratorFile(url, path string, mode os.FileMode) error {
	migratorFilesMu.Lock() // a revocation pulls too
	defer migratorFilesMu.Unlock()
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: agentServerTLSConfig(), DisableKeepAlives: true},
	}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil || len(body) == 0 {
		return err
	}
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, body) {
		return nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, mode); err != nil {
		return err
	}
	if u, err := user.Lookup("kvm-migrator"); err == nil {
		if uid, _ := strconv.Atoi(u.Uid); uid > 0 {
			if gid, _ := strconv.Atoi(u.Gid); gid > 0 {
				_ = os.Chown(tmp, uid, gid)
			}
		}
	}
	return os.Rename(tmp, path)
}

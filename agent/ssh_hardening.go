package main

// Which key another hypervisor must have when a migration connects to it over
// SSH. The server collects the host keys from the agents, and every agent keeps
// the whole list in knownHostsPath (see known_hosts_sync.go).
//
// By default a host that is not in the list is accepted the first time, and
// refused when its key changes. With Features.SSHStrictHostKeyChecking the
// server adds strict_host_key=yes to a migration, and only the list counts.

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

var sshStrictMode atomic.Bool

// setSSHStrict is called at the top of MIGRATE and OFFLINE_MIGRATE with the
// request's strict_host_key parameter.
func setSSHStrict(on bool) { sshStrictMode.Store(on) }

// sshHostKeyOpts are the options for ssh and scp. The agent runs as root, so
// without them ssh would not look into the list.
func sshHostKeyOpts() []string {
	check, files := "accept-new", "~/.ssh/known_hosts "+knownHostsPath
	if sshStrictMode.Load() {
		check, files = "yes", knownHostsPath
	}
	return []string{"-o", "StrictHostKeyChecking=" + check, "-o", "UserKnownHostsFile=" + files, "-o", "BatchMode=yes"}
}

// migrationURI builds the libvirt URI of the destination of a live migration:
// qemu+tls when both hosts are enrolled, else qemu+ssh with the key that all
// hosts accept for kvm-migrator. The caller runs done when it no longer uses it.
func migrationURI(dest, transport string) (uri string, done func(), err error) {
	if transport == "tls" {
		// libvirt checks the chain against /etc/pki/CA/cacert.pem on both sides.
		return fmt.Sprintf("qemu+tls://%s/system", inURL(dest)), func() {}, nil
	}
	// libvirt starts ssh itself, and knows no option for the host keys but
	// one that turns the check off.
	path, err := sshCommandFile()
	if err != nil {
		return "", nil, fmt.Errorf("prepare the SSH connection: %w", err)
	}
	return fmt.Sprintf("qemu+ssh://%s@%s/system?keyfile=%s&command=%s", migratorUser, inURL(dest), url.QueryEscape(migratorKey), url.QueryEscape(path)),
		func() { _ = os.Remove(path) }, nil
}

// sshCommandFile writes a program that is ssh with sshHostKeyOpts. ssh takes the
// first value that it finds for an option. The folder of the agent is one from
// which programs can be started; /tmp may be mounted without that.
func sshCommandFile() (path string, err error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(self), ".migrate-ssh-*")
	if err != nil {
		return "", err
	}
	quoted := make([]string, 0, 6)
	for _, opt := range sshHostKeyOpts() {
		quoted = append(quoted, shellQuote(opt))
	}
	_, err = fmt.Fprintf(f, "#!/bin/sh\nexec ssh %s \"$@\"\n", strings.Join(quoted, " "))
	if err == nil {
		err = f.Chmod(0o700)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return f.Name(), err
}

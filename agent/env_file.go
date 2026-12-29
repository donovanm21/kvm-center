package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"strings"
)

// agentEnvFile holds the settings an operator made for the agent of this
// host, one KEY=VALUE per line. The agent reads it itself: the unit of a host
// is written once by install.sh, updates replace only the binary.
const agentEnvFile = "/etc/kvm-center/agent.env"

// loadAgentEnvFile puts the settings of the file into the environment.
// Variables that are already set, for example by `systemctl edit`, win. A
// missing file is fine; one that cannot be read is an error, because it may
// ask for certificate checks. It returns what the operator should know.
func loadAgentEnvFile(path string) (notes []string, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	preset := map[string]bool{}
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		preset[key] = true
	}
	var names []string
	for i, line := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		key, value, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !ok || key == "" || strings.ContainsAny(key, " \t") {
			// Not the text of the line: it could be a secret.
			notes = append(notes, fmt.Sprintf("%s: line %d is not KEY=VALUE and is ignored", path, i+1))
			continue
		}
		if n := len(value); n >= 2 && (value[0] == '"' || value[0] == '\'') && value[n-1] == value[0] {
			value = value[1 : n-1]
		}
		if preset[key] {
			notes = append(notes, fmt.Sprintf("%s: %s is already set in the service's environment, which wins", path, key))
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return notes, fmt.Errorf("line %d: %w", i+1, err)
		}
		names = append(names, key)
	}
	if len(names) > 0 {
		notes = append(notes, fmt.Sprintf("settings from %s: %s", path, strings.Join(names, ", ")))
	}
	return notes, nil
}

// applyAgentEnvFile loads the file and gives server and port, when the command
// line does not name them, the values it holds.
func applyAgentEnvFile(path string, flags *flag.FlagSet, serverURL *string, cmdPort *int) {
	notes, err := loadAgentEnvFile(path)
	for _, note := range notes {
		log.Print(note)
	}
	if err != nil {
		log.Fatalf("cannot read the settings in %s: %v", path, err)
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if !given["server"] {
		*serverURL = envOrDefault("KVM_CENTER_SERVER", *serverURL)
	}
	if !given["port"] {
		*cmdPort = intEnvOrDefault("KVM_CENTER_AGENT_PORT", *cmdPort)
	}
}

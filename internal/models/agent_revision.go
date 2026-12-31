package models

import "regexp"

var fullRevision = regexp.MustCompile("^[0-9a-f]{40}$")

// AgentBuildRevision accepts the full source stamp used by packaged agents.
// Development, dirty and abbreviated builds cannot identify an exact commit.
// This is self-reported metadata, never an authorization or compatibility check.
func AgentBuildRevision(stamp string) string {
	if !fullRevision.MatchString(stamp) {
		return ""
	}
	return stamp
}

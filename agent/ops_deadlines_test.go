package main

import "time"

// On a busy CI runner a write to disk can take seconds. The agent then refuses
// the command, which is right, but not what most tests are about.
func init() { opsDBOpenTimeout, opsLookupDeadline = time.Minute, time.Minute }

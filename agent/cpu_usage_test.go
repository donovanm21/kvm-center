package main

import "testing"

func TestHostCPUUsage(t *testing.T) {
	const before = "cpu  1000 100 500 8000 200 10 20 5 600 50\ncpu0 1 2 3 4\n"
	for name, c := range map[string]struct {
		after string
		want  float64
	}{
		"half of it used by VMs":       {"cpu  1500 100 500 8500 200 10 20 5 1100 50", 50},
		"VMs with a lower priority":    {"cpu  1000 600 500 8500 200 10 20 5 600 550", 50},
		"only the host itself":         {"cpu  1100 100 600 8800 200 10 20 5 600 50", 20},
		"all kinds of work":            {"cpu  1010 110 510 8950 200 20 30 15 600 50", 5.94},
		"idle but waiting for a disk":  {"cpu  1000 100 500 8100 1100 10 20 5 600 50", 0},
		"the wait was counted down":    {"cpu  1000 100 500 8110 190 10 20 5 600 50", 0},
		"no time has passed":           {before, 0},
		"an old kernel without the VM": {"cpu  1500 100 500 8500 200 10 20 5", 50},
		"nothing readable":             {"intr 1 2 3", 0},
	} {
		if got := cpuUsageBetween(parseCPUStat(before), parseCPUStat(c.after)); got != c.want {
			t.Errorf("%s: %v %%, want %v %%", name, got, c.want)
		}
	}
}

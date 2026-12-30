package main

import (
	"net"
	"testing"
)

// The server knows a host by its address, so no two demo hosts may share one.
func TestEveryHostHasItsOwnAddress(t *testing.T) {
	seen := map[string]int{}
	for i := 1; i <= demoHostCount; i++ {
		ip := hostIP(i)
		if net.ParseIP(ip) == nil {
			t.Errorf("host %d: %q is not an address", i, ip)
		}
		if other := seen[ip]; other != 0 {
			t.Errorf("hosts %d and %d share %s", other, i, ip)
		}
		seen[ip] = i
	}
}

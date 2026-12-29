package main

import (
	"slices"
	"testing"
)

func TestBridgesWithoutAConnectedPortAreListed(t *testing.T) {
	connected, empty := parseBridges(`3: vmnet: <NO-CARRIER,BROADCAST,MULTICAST,UP> mtu 1500 qdisc noqueue state DOWN mode DEFAULT group default qlen 1000
    link/ether 00:00:00:00:00:00 brd ff:ff:ff:ff:ff:ff
4: br0: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 1500 qdisc noqueue state UP mode DEFAULT group default qlen 1000
    link/ether 52:54:00:14:3b:d5 brd ff:ff:ff:ff:ff:ff
5: off: <BROADCAST,MULTICAST> mtu 1500 qdisc noop state DOWN mode DEFAULT group default qlen 1000
    link/ether 52:54:00:14:3b:d6 brd ff:ff:ff:ff:ff:ff
6: isolated@if7: <NO-CARRIER,BROADCAST,MULTICAST,UP> mtu 1500 qdisc noqueue state DOWN mode DEFAULT group default qlen 1000
`)
	if !slices.Equal(connected, []string{"br0"}) || !slices.Equal(empty, []string{"isolated", "vmnet"}) {
		t.Errorf("connected %v, empty %v", connected, empty)
	}
}

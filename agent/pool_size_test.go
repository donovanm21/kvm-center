package main

import "testing"

func TestPoolSizesInEveryUnitOfVirsh(t *testing.T) {
	for in, want := range map[string]float64{
		"908.00 KiB": 0, "512.00 B": 0, "0.00 B": 0,
		"512.00 MiB": 0.5, "17.43 MiB": 0.02, "476.44 GiB": 476.44,
		"1.50 TiB": 1536, "2.00 PiB": 2 * 1024 * 1024,
		"": 0, "12": 0, "12 parsecs": 0,
	} {
		if got := parsePoolSize(in); got != want {
			t.Errorf("%q is %v GB, want %v", in, got, want)
		}
	}
}

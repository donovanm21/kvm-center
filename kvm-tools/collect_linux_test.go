package main

import "testing"

func TestMountPath(t *testing.T) {
	for in, want := range map[string]string{
		`/`:                    "/",
		`/mnt/my\040data`:      "/mnt/my data",
		`/a\011b\012c\134040d`: "/a\tb\nc\\040d", // a backslash before 040 is not a space
	} {
		if got := mountPath.Replace(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

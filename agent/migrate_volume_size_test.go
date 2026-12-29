package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The output of a current qemu-img: the file below the image comes first and
// has a "virtual-size" of its own.
const qemuImgInfoWithChildren = `{
    "children": [
        {
            "name": "file",
            "info": {
                "children": [],
                "virtual-size": 197120,
                "filename": "disk.qcow2",
                "format": "file",
                "actual-size": 200704
            }
        }
    ],
    "virtual-size": 1073741824,
    "filename": "disk.qcow2",
    "cluster-size": 65536,
    "format": "qcow2",
    "actual-size": 200704
}`

func TestSourceVirtualSizeIsTheImagesNotTheFiles(t *testing.T) {
	for name, tc := range map[string]struct {
		output string
		want   uint64
	}{
		"children first":     {qemuImgInfoWithChildren, 1073741824},
		"older, no children": {`{"virtual-size": 1048576, "format": "raw"}`, 1048576},
		"no size":            {`{"format": "raw"}`, 0},
		"not JSON":           {`qemu-img: warning`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			script := "#!/bin/sh\ncat <<'EOF'\n" + tc.output + "\nEOF\n"
			if err := os.WriteFile(filepath.Join(dir, "qemu-img"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			got, err := sourceVirtualSize("/disk.qcow2", "qcow2")
			if got != tc.want || (err != nil) != (tc.want == 0) {
				t.Fatalf("size %d, error %v; want %d", got, err, tc.want)
			}
		})
	}
}

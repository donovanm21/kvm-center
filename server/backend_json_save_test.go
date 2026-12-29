package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestJSONBackendSaveDoesNotValidateItsOwnFileAgain(t *testing.T) {
	h := &historyState{Version: historyVersion, Hosts: map[string]hostHistory{}}
	for i := range 4 {
		var points []historyBucket
		for j := range int64(historyMaxPoints) {
			points = append(points, historyBucket{T: 1_800_000_000 + j*historyBucketSeconds, N: 1})
		}
		h.Hosts[fmt.Sprint("host-", i)] = hostHistory{Last: points[len(points)-1].T, Points: points}
	}
	d := &persistData{HostHistory: h}
	b := NewJSONBackend(filepath.Join(t.TempDir(), "data.json"))
	save := func() {
		if err := b.Save(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	save()
	load := testing.AllocsPerRun(1, func() {
		if _, err := b.Load(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	if n := testing.AllocsPerRun(1, save); n > load/2 {
		t.Fatalf("a save makes %.0f allocations, reading and validating the file makes %.0f", n, load)
	}
}

// A file that this process did not write is still checked before it is replaced.
func TestJSONBackendSaveChecksAFileThatChanged(t *testing.T) {
	b := NewJSONBackend(filepath.Join(t.TempDir(), "data.json"))
	d := &persistData{ConsoleSecret: "own"}
	if err := b.Save(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	own, err := os.ReadFile(b.Path)
	if err != nil {
		t.Fatal(err)
	}
	unknown := bytes.Replace(own, []byte("{"), []byte(`{"from_a_newer_version": {},`), 1)
	if !json.Valid(unknown) {
		t.Fatalf("bad fixture %s", unknown)
	}
	for name, raw := range map[string][]byte{"unknown field": unknown, "damaged": own[:len(own)/2]} {
		if err := os.WriteFile(b.Path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := b.Save(context.Background(), d); err == nil {
			t.Errorf("%s: the file was replaced", name)
		}
		if kept, _ := os.ReadFile(b.Path); !bytes.Equal(kept, raw) {
			t.Errorf("%s: the file was changed", name)
		}
	}
	if err := os.WriteFile(b.Path, own, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := b.Save(context.Background(), d); err != nil {
		t.Errorf("after the file was put back: %v", err)
	}
}

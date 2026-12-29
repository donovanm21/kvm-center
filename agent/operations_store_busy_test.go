package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// Every pooled connection must wait for another writer. With the settings on
// one connection only, the rest failed at once with SQLITE_BUSY and a VM
// command was reported as failed.
func TestOperationsStoreWaitsForAnotherWriterOnEveryConnection(t *testing.T) {
	store, err := OpenOperationsStore(filepath.Join(t.TempDir(), "operations.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Hold all connections at once, so that each one is a different one.
	conns := make([]*sql.Conn, store.db.Stats().MaxOpenConnections)
	for i := range conns {
		if conns[i], err = store.db.Conn(ctx); err != nil {
			t.Fatal(err)
		}
		defer conns[i].Close()
		for pragma, want := range map[string]int{"busy_timeout": 5000, "synchronous": 2, "foreign_keys": 1} {
			var got int
			if err := conns[i].QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("connection %d: %s = %d, want %d", i, pragma, got, want)
			}
		}
	}

	const write = `INSERT INTO operations(request_id,action,state,submitted_at) VALUES(?,'START','running',1)`
	if _, err := conns[0].ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if _, err := conns[0].ExecContext(ctx, write, "first"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := conns[len(conns)-1].ExecContext(ctx, write, "second")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("second writer did not wait for the first: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := conns[0].ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("second writer failed after the first had finished: %v", err)
	}
}

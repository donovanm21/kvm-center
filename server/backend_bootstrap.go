package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"
)

const (
	mongoBootAttempts   = 5
	mongoBootRetryDelay = 3 * time.Second
)

// A configured Mongo database is authoritative. Startup failures never select
// a potentially stale JSON file. Retry readiness for a bounded cold start.
func bootstrapBackend(mongoURL, mongoDB, dataFile string) (Backend, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 110*time.Second)
	defer cancel()
	return bootstrapBackendWith(ctx, mongoURL, dataFile, func() Backend {
		return NewMongoBackend(mongoURL, mongoDB)
	}, func(ctx context.Context) error {
		timer := time.NewTimer(mongoBootRetryDelay)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
}

func closeBootBackend(b Backend) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = b.Close(ctx)
}

// Dependencies are explicit so readiness, load and migration failures can be
// exercised with synthetic backends without services or timing sleeps.
func bootstrapBackendWith(ctx context.Context, mongoURL, dataFile string, newMongo func() Backend, retry func(context.Context) error) (Backend, error) {
	// An interrupted import may have written only some collections. Do
	// not serve a partial store or switch to JSON while recovery is pending.
	if _, err := os.Lstat(dataFile + ".importing"); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("unfinished database import or inaccessible marker. Verify the source and destination before restarting")
	}
	if strings.TrimSpace(mongoURL) == "" {
		marker, err := os.ReadFile(dataFile + ".backend")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("backend selection marker unreadable; startup stopped")
		}
		kind := strings.TrimSpace(string(marker))
		if kind == "mongo" {
			return nil, fmt.Errorf("Mongo configuration missing for prior Mongo installation; restore configuration before startup. To change to a JSON file on purpose, put a copy of the data at %[1]s and delete %[1]s.backend", dataFile)
		}
		if err == nil && kind != "json" {
			return nil, errors.New("backend selection marker unrecognized; startup stopped")
		}
		return NewJSONBackend(dataFile), nil
	}
	// A backup overlay requests explicit fresh-destination restore. Detect it
	// before Info/Load can initialize indexes on an existing destination.
	var hasSource, overlayRestore bool
	if raw, err := os.ReadFile(dataFile); err == nil {
		hasSource = true
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, errors.New("invalid existing recovery JSON; startup stopped before database initialization")
		}
		{
			for key := range fields {
				if strings.EqualFold(key, "entity_bson_overlay") || strings.EqualFold(key, "legacy_history_state") || strings.EqualFold(key, "affinity_state") || strings.EqualFold(key, "guest_update_state") || strings.EqualFold(key, "guest_grow_state") {
					overlayRestore = true
				}
			}
		}
		if overlayRestore {
			if _, err := NewJSONBackend(dataFile).Load(ctx); err != nil {
				return nil, errors.New("invalid entity overlay recovery source")
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("recovery source inaccessible")
	}
	var mb Backend
	for attempt := 1; attempt <= mongoBootAttempts; attempt++ {
		mb = newMongo()
		if overlayRestore {
			target, ok := mb.(*MongoBackend)
			if !ok {
				return nil, errors.New("entity overlay recovery requires Mongo destination")
			}
			if err := target.requireEmptyRestoreTarget(ctx); err != nil {
				closeBootBackend(mb)
				if errors.Is(err, errRestoreTargetNotEmpty) {
					return nil, fmt.Errorf("the database holds data already, and %s can only be imported into an empty one. To use the database as it is, move the file away; to import the file, use an empty database", dataFile)
				}
				return nil, fmt.Errorf("%s cannot be imported: the database cannot be read: %s", dataFile, mongoFault(err.Error()))
			}
		}
		readyCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		info := mb.Info(readyCtx)
		cancel()
		if info.Healthy {
			break
		}
		closeBootBackend(mb)
		mb = nil
		// Driver errors can include credential-bearing connection details. Report
		// stage, attempt and kind of fault only, never the supplied URI or raw
		// driver error.
		fault := mongoFault(info.Error)
		if attempt == mongoBootAttempts || ctx.Err() != nil {
			return nil, errors.New("Mongo readiness failed within startup retry budget; JSON fallback disabled: " + fault)
		}
		log.Printf("mongo: not ready: %s; retrying (attempt %d/%d)", fault, attempt, mongoBootAttempts)
		if retry(ctx) != nil {
			return nil, errors.New("Mongo startup retry canceled; JSON fallback disabled")
		}
	}
	ok := false
	defer func() {
		if !ok {
			closeBootBackend(mb)
		}
	}()
	loadCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	d, err := mb.Load(loadCtx)
	if err != nil {
		return nil, errors.New("Mongo initial load failed; JSON fallback disabled")
	}
	if d == nil {
		return nil, errors.New("Mongo initial load returned no snapshot")
	}
	if hasSource && (overlayRestore || len(d.Hosts) == 0) {
		if err := importBootSource(loadCtx, dataFile, mb, overlayRestore); err != nil {
			return nil, err
		}
	}
	ok = true
	return mb, nil
}

// An inventory with no hosts can still have accounts, policies and other
// state. Check the database itself, including collections outside persistData.
// An explicit overlay restore already enforces an empty destination both
// before initialization and immediately before writing.
func importBootSource(ctx context.Context, path string, dst Backend, overlayRestore bool) error {
	if !overlayRestore {
		target, ok := dst.(interface{ requireEmptyRestoreTarget(context.Context) error })
		if !ok {
			return errors.New("cannot verify the import destination")
		}
		err := target.requireEmptyRestoreTarget(ctx)
		if errors.Is(err, errRestoreTargetNotEmpty) {
			log.Print("mongo: existing database selected. Leaving legacy JSON in place")
			return nil
		}
		if err != nil {
			return errors.New("could not verify that the Mongo import destination is empty")
		}
	}
	if _, err := os.Lstat(path + ".migrated"); !errors.Is(err, os.ErrNotExist) {
		return errors.New("previous migration archive exists or is inaccessible. Check the source before importing")
	}
	pending := path + ".importing"
	f, err := os.OpenFile(pending, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("cannot mark the start of the database import")
	}
	if err := f.Close(); err != nil {
		return errors.New("cannot close the database import marker")
	}
	if err := migrateBackend(ctx, NewJSONBackend(path), dst); err != nil {
		return errors.New("Mongo legacy migration failed. Verify the destination before retrying")
	}
	if err := os.Rename(path, path+".migrated"); err != nil {
		return errors.New("Mongo migration completed but source archive failed. Startup stopped for recovery")
	}
	// The source is now archived. A stop before Store hydration must not
	// allow a restart without Mongo configuration to open an empty JSON store.
	if err := recordMongoBackend(path); err != nil {
		return errors.New("Mongo migration completed but backend selection could not be recorded. Startup stopped for recovery")
	}
	if err := os.Remove(pending); err != nil {
		return errors.New("Mongo migration completed but the import marker could not be cleared")
	}
	return nil
}

// Validate the Store's actual hydration before listeners or background workers
// start. This catches a second Load failure after bootstrap readiness succeeds.
func initializeBootStore(backend Backend, dataFile string) (*Store, error) {
	store := NewStoreWithBackend(backend, dataFile)
	if !store.saveGateOpen {
		closeBootBackend(backend)
		return nil, fmt.Errorf("%s store hydration failed; startup stopped", backend.Name())
	}
	if backend.Name() == "mongo" {
		// Imports already recorded the selection before clearing their guard.
		// Other Mongo starts first record it here, after successful hydration.
		if err := recordMongoBackend(dataFile); err != nil {
			closeBootBackend(backend)
			return nil, errors.New("cannot record Mongo backend selection; startup stopped")
		}
	}
	return store, nil
}

// Replace the marker atomically; a failed write must not erase a prior selection.
func recordMongoBackend(dataFile string) error {
	target := dataFile + ".backend"
	f, err := os.CreateTemp(dirOf(dataFile), ".backend-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString("mongo\n"); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), target)
}

// mongoFault names the kind of a driver error in fixed words: the error itself
// can contain the password. The first match counts.
func mongoFault(driverError string) string {
	for _, f := range [][2]string{
		{"unsupported ", "the database holds something that this version cannot read safely, such as data of another version"},
		{"x509:", "its certificate is not accepted (a private CA is named with tlsCAFile=<file> in the address)"},
		{"no such file", "a file named in the address does not exist (in a container: is it mounted?)"},
		{"permission denied", "a file named in the address cannot be read by the server's user"},
		{"no such host", "the host name in the address is not known"},
		{"error parsing uri", "the address is not valid (special characters in the password must be percent-encoded)"},
		{"AuthenticationFailed", "it refuses the user or the password (or authSource is missing or wrong)"},
		{"not authorized", "the user lacks readWrite on the database"},
		{"connection refused", "nothing listens at the address"},
		{"socket was unexpectedly closed", "it closes the connection (does it require TLS?)"},
		{"context deadline exceeded", "it does not answer"},
		{"server selection", "it does not answer"},
	} {
		if strings.Contains(driverError, f[0]) {
			return f[1]
		}
	}
	return "a fault without a known description"
}

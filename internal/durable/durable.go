// Package durable writes files that a power cut must not leave empty.
//
// A file that is written, closed and renamed over an old one is not on the disk
// yet. XFS, for example, can keep the new name and lose the content, so that
// neither the old file nor the new one is left.
package durable

import (
	"errors"
	"os"
)

// Sync writes a file through to the disk. A variable for tests.
var Sync = (*os.File).Sync

// WriteFile is os.WriteFile, but returns when the content is on the disk.
func WriteFile(name string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return Close(f, err)
}

// Close closes a file that was written, with the given result, after its
// content is on the disk.
func Close(f *os.File, err error) error {
	if err == nil {
		err = Sync(f)
	}
	return errors.Join(err, f.Close())
}

package durable

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFileSyncsTheContent(t *testing.T) {
	t.Cleanup(func() { Sync = (*os.File).Sync })
	path := filepath.Join(t.TempDir(), "key")
	synced := ""
	Sync = func(f *os.File) error {
		b, err := os.ReadFile(f.Name())
		synced = string(b)
		return err
	}
	for _, data := range []string{"a longer first content", "second"} {
		if err := WriteFile(path, []byte(data), 0o600); err != nil || synced != data {
			t.Errorf("%v, on the disk: %q, want %q", err, synced, data)
		}
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Error(st, err)
	}
	full := errors.New("no space left on device") // some file systems notice it only now
	Sync = func(*os.File) error { return full }
	if err := WriteFile(path, []byte("x"), 0o600); !errors.Is(err, full) {
		t.Error(err)
	}
	if err := WriteFile(filepath.Join(path, "x"), nil, 0o600); err == nil {
		t.Error("no error without a folder")
	}
}

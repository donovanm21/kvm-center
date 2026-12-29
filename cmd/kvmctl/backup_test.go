package main

import (
	"os"
	"path/filepath"
	"testing"

	"kvm-center/internal/backupcrypt"
)

func TestBackupDecrypt(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // no login
	data, err := backupcrypt.Encrypt([]byte("tarball"), "secret")
	if err != nil {
		t.Fatal(err)
	}
	enc := filepath.Join(t.TempDir(), "b.tar.gz.enc")
	if err := os.WriteFile(enc, data, 0o600); err != nil {
		t.Fatal(err)
	}
	plain := enc[:len(enc)-len(".enc")]

	t.Setenv("KVMCTL_BACKUP_PASSPHRASE", "wrong")
	if cmdBackup([]string{"decrypt", enc}) == 0 {
		t.Fatal("a wrong passphrase is a success")
	}
	if _, err := os.Stat(plain); !os.IsNotExist(err) {
		t.Fatalf("a file was left: %v", err)
	}

	// The passphrase typed at the prompt.
	t.Setenv("KVMCTL_BACKUP_PASSPHRASE", "")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.WriteString("secret\r\n")
	w.Close()
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old }()
	if code := cmdBackup([]string{"decrypt", enc}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	got, err := os.ReadFile(plain)
	if err != nil || string(got) != "tarball" {
		t.Fatalf("%q, %v", got, err)
	}

	t.Setenv("KVMCTL_BACKUP_PASSPHRASE", "secret")
	if cmdBackup([]string{"decrypt", enc}) == 0 {
		t.Fatal("overwrote the file")
	}
	if code := cmdBackup([]string{"decrypt", enc, "--out", plain + ".2"}); code != 0 {
		t.Fatalf("--out: exit %d", code)
	}
	for _, args := range [][]string{nil, {"decrypt"}, {"open", enc}, {"decrypt", plain}} {
		if cmdBackup(args) == 0 {
			t.Errorf("%q is a success", args)
		}
	}
}

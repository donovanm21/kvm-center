package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"os"
	"strings"

	"kvm-center/internal/backupcrypt"
)

// cmdBackup works on files only. It is needed when the server is gone.
func cmdBackup(args []string) int {
	fail := func(v ...any) int {
		fmt.Fprintln(os.Stderr, append([]any{"backup:"}, v...)...)
		return 1
	}
	if len(args) < 2 || args[0] != "decrypt" || strings.HasPrefix(args[1], "-") {
		return fail("use: kvmctl backup decrypt <file.tar.gz.enc> [--out <file>]")
	}
	in := args[1]
	fs := flag.NewFlagSet("backup decrypt", flag.ExitOnError)
	out := fs.String("out", strings.TrimSuffix(in, ".enc"), "file to write")
	_ = fs.Parse(args[2:])
	if surplus(fs.Args()) {
		return 1
	}
	if *out == in {
		return fail("the name does not end in .enc: say where to write with --out")
	}
	data, err := os.ReadFile(in)
	if err != nil {
		return fail(err)
	}
	pass := os.Getenv("KVMCTL_BACKUP_PASSPHRASE")
	if pass == "" {
		fmt.Fprint(os.Stderr, "Passphrase (visible while you type): ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if pass = strings.TrimRight(line, "\r\n"); pass == "" {
			return fail("no passphrase")
		}
	}
	plain, err := backupcrypt.Decrypt(data, pass)
	if err != nil {
		return fail(in+":", err)
	}
	// The tarball holds keys: only the user may read it, and nothing is
	// overwritten.
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fail(err)
	}
	_, err = bytes.NewReader(plain).WriteTo(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(*out)
		return fail(err)
	}
	fmt.Println("wrote", *out)
	return 0
}
